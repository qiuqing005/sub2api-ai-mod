//go:build unit

package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func capacityResponse(model string) *http.Response {
	return &http.Response{StatusCode: 503, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(
		`{"error":{"code":503,"status":"UNAVAILABLE","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"MODEL_CAPACITY_EXHAUSTED","metadata":{"model":"` + model + `"}}]}}`))}
}

func clearCapacityCooldown(t *testing.T, accountID int64, model string) {
	t.Helper()
	cleanup := func() {
		modelCapacityExhaustedMu.Lock()
		delete(modelCapacityExhaustedUntil, antigravityCapacityKey(accountID, model))
		modelCapacityExhaustedMu.Unlock()
	}
	cleanup()
	t.Cleanup(cleanup)
}

func capacityParams(c *gin.Context, account *Account, upstream HTTPUpstream, model string) antigravityRetryLoopParams {
	return antigravityRetryLoopParams{ctx: c.Request.Context(), c: c, account: account,
		httpUpstream: upstream, handleError: testConnectionHandleError,
		accessToken: "test-token", action: "streamGenerateContent", body: []byte(`{}`), requestedModel: model}
}

func TestAntigravityCapacityBudgetIncludesUpstreamWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const model = "budget-model"
		account := newAntigravityCompatAccount(AccountTypeOAuth)
		clearCapacityCooldown(t, account.ID, model)
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest("POST", "/v1/responses", nil)
		upstream := &queuedHTTPUpstreamStub{responses: []*http.Response{capacityResponse(model)},
			errors: []error{nil, context.Canceled}, onCall: func(req *http.Request, u *queuedHTTPUpstreamStub) {
				if u.callCount > 1 {
					<-req.Context().Done()
				}
			}}
		start := time.Now()
		result, err := (&AntigravityGatewayService{}).antigravityRetryLoop(capacityParams(c, account, upstream, model))
		require.NoError(t, err)
		require.Equal(t, 503, result.resp.StatusCode)
		_ = result.resp.Body.Close()
		require.Equal(t, 8*time.Second, time.Since(start))
		require.Equal(t, 2, upstream.callCount)
		require.NoError(t, c.Request.Context().Err(), "capacity timeout must not cancel the client")
	})
}

func TestAntigravityCapacitySuccessKeepsStreamAlive(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const model = "stream-budget-model"
		account := newAntigravityCompatAccount(AccountTypeOAuth)
		clearCapacityCooldown(t, account.ID, model)
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest("POST", "/v1/responses", nil)
		var streamContext context.Context
		upstream := &queuedHTTPUpstreamStub{responses: []*http.Response{
			capacityResponse(model), {StatusCode: 200, Body: io.NopCloser(strings.NewReader("ok"))},
		}, onCall: func(req *http.Request, _ *queuedHTTPUpstreamStub) {
			streamContext = req.Context()
			time.Sleep(100 * time.Millisecond)
		}}
		result, err := (&AntigravityGatewayService{}).antigravityRetryLoop(capacityParams(c, account, upstream, model))
		require.NoError(t, err)
		require.Equal(t, 200, result.resp.StatusCode)
		require.Equal(t, UsageRequestMetrics{RetryCount: 1, RetryDurationMs: 1100}, UsageRequestMetricsFromContext(c.Request.Context()))
		time.Sleep(20 * time.Second)
		require.NoError(t, streamContext.Err())
		body, err := io.ReadAll(result.resp.Body)
		require.NoError(t, err)
		require.Equal(t, "ok", string(body))
		_ = result.resp.Body.Close()
		require.ErrorIs(t, streamContext.Err(), context.Canceled)
	})
}

func TestAntigravityCapacityCooldownAndMetricsAcrossAccounts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const model = "isolated-capacity-model"
		first := newAntigravityCompatAccount(AccountTypeOAuth)
		second := newAntigravityCompatAccount(AccountTypeOAuth)
		second.ID++
		clearCapacityCooldown(t, first.ID, model)
		clearCapacityCooldown(t, second.ID, model)
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest("POST", "/v1/responses", nil)
		upstream := &queuedHTTPUpstreamStub{responses: []*http.Response{
			capacityResponse(model), capacityResponse(model), capacityResponse(model),
			capacityResponse(model), {StatusCode: 200, Body: io.NopCloser(strings.NewReader("ok"))},
		}, onCall: func(_ *http.Request, _ *queuedHTTPUpstreamStub) { time.Sleep(100 * time.Millisecond) }}
		svc := &AntigravityGatewayService{}
		result, err := svc.antigravityRetryLoop(capacityParams(c, first, upstream, model))
		require.NoError(t, err)
		require.Equal(t, 503, result.resp.StatusCode)
		_ = result.resp.Body.Close()
		require.Equal(t, 3, upstream.callCount)

		_, err = svc.antigravityRetryLoop(capacityParams(c, first, upstream, model))
		_, switchAccount := IsAntigravityAccountSwitchError(err)
		require.True(t, switchAccount)
		require.Equal(t, 3, upstream.callCount, "cooling account should not send another request")

		time.Sleep(200 * time.Millisecond)
		result, err = svc.antigravityRetryLoop(capacityParams(c, second, upstream, model))
		require.NoError(t, err)
		require.Equal(t, 200, result.resp.StatusCode, "other account must retain its brief capacity retry")
		_ = result.resp.Body.Close()
		metrics := UsageRequestMetricsFromContext(c.Request.Context())
		require.Equal(t, UsageRequestMetrics{RetryCount: 4, RetryDurationMs: 3600}, metrics)
		queued := PropagateUsageRequestMetrics(c.Request.Context(), context.Background())
		ResetOpsGatewayLatencyObservation(c)
		BeginOpsGatewayLatencyObservation(c)
		require.Equal(t, metrics, UsageRequestMetricsFromContext(queued))
	})
}

func TestObservedGenerationTransportsKeepRetryMetrics(t *testing.T) {
	for _, kind := range []string{"http", "tls", "openai", "antigravity"} {
		t.Run(kind, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c, _ := gin.CreateTestContext(httptest.NewRecorder())
				c.Request = httptest.NewRequest("POST", "/v1/messages", nil)
				upstream := &queuedHTTPUpstreamStub{responses: []*http.Response{
					{StatusCode: 503, Body: io.NopCloser(strings.NewReader("busy"))},
					{StatusCode: 200, Body: io.NopCloser(strings.NewReader("ok"))},
				}, onCall: func(_ *http.Request, _ *queuedHTTPUpstreamStub) { time.Sleep(100 * time.Millisecond) }}
				account := &Account{ID: 1, Type: AccountTypeAPIKey}
				req := httptest.NewRequest("POST", "https://upstream.test/v1/messages", nil)
				for attempt := 0; attempt < 2; attempt++ {
					var resp *http.Response
					var err error
					switch kind {
					case "http":
						resp, err = observeHTTPUpstream(c, upstream).Do(req, "", 1, 1)
					case "tls":
						resp, err = observeHTTPUpstream(c, upstream).DoWithTLS(req, "", 1, 1, nil)
					case "openai":
						resp, err = (&OpenAIGatewayService{httpUpstream: upstream}).doOpenAIUpstream(req, "", account, c)
					case "antigravity":
						resp, err = (&AntigravityGatewayService{}).doAntigravityRequest(upstream, req, "", account, c)
					}
					require.NoError(t, err)
					_ = resp.Body.Close()
					if attempt == 0 {
						time.Sleep(700 * time.Millisecond)
					}
				}
				require.Equal(t, UsageRequestMetrics{RetryCount: 1, RetryDurationMs: 800}, UsageRequestMetricsFromContext(c.Request.Context()))
			})
		})
	}
}
