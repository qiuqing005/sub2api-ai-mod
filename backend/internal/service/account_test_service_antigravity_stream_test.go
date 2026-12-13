//go:build unit

package service

import (
	"context"
	"errors"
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

type antigravityTimedTestWriter struct {
	*httptest.ResponseRecorder
	flushTimes    []time.Time
	failHeartbeat bool
}

func (w *antigravityTimedTestWriter) Write(data []byte) (int, error) {
	if w.failHeartbeat && strings.HasPrefix(string(data), ": ping") {
		return 0, io.ErrClosedPipe
	}
	return w.ResponseRecorder.Write(data)
}

func (w *antigravityTimedTestWriter) Flush() {
	w.flushTimes = append(w.flushTimes, time.Now())
	w.ResponseRecorder.Flush()
}

func TestAntigravityAccountTestKeepsStreamAliveWhileWaiting(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		upstream := &queuedHTTPUpstreamStub{
			onCall: func(_ *http.Request, _ *queuedHTTPUpstreamStub) {
				time.Sleep(20 * time.Second)
			},
			responses: []*http.Response{{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader("data: {\"response\":{\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"OK\"}]}}]}}\n\n")),
			}},
		}
		svc := &AccountTestService{antigravityGatewayService: &AntigravityGatewayService{
			tokenProvider: &AntigravityTokenProvider{}, httpUpstream: upstream,
		}}
		writer := &antigravityTimedTestWriter{ResponseRecorder: httptest.NewRecorder()}
		c, _ := gin.CreateTestContext(writer)
		c.Request = httptest.NewRequest(http.MethodPost, "/test", nil).WithContext(context.Background())
		err := svc.testAntigravityAccountConnection(c, newAntigravityCompatAccount(AccountTypeOAuth), "claude-sonnet-4-6", "")
		require.NoError(t, err)
		require.Contains(t, writer.Body.String(), `"type":"test_complete","success":true`)
		for i := 1; i < len(writer.flushTimes); i++ {
			require.LessOrEqual(t, writer.flushTimes[i].Sub(writer.flushTimes[i-1]), 5*time.Second,
				"An idle test stream can be disconnected by the browser's proxy before the upstream result arrives")
		}
	})
}

func TestAntigravityAccountTestCapacityFailureIsBoundedAndDoesNotChangeGatewayCooldown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const model = "test-capacity-connection-only"
		body := `{"error":{"code":503,"message":"No capacity available","status":"UNAVAILABLE","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"MODEL_CAPACITY_EXHAUSTED","metadata":{"model":"` + model + `"}}]}}`
		upstream := &mockSmartRetryUpstream{
			responses: []*http.Response{{StatusCode: http.StatusServiceUnavailable, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}},
			errors:    []error{nil}, repeatLast: true,
		}
		account := newAntigravityCompatAccount(AccountTypeOAuth)
		account.Credentials["model_mapping"] = map[string]any{model: model}
		svc := &AccountTestService{antigravityGatewayService: &AntigravityGatewayService{
			tokenProvider: &AntigravityTokenProvider{}, httpUpstream: upstream,
		}}
		writer := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(writer)
		c.Request = httptest.NewRequest(http.MethodPost, "/test", nil)
		started := time.Now()
		err := svc.testAntigravityAccountConnection(c, account, model, "")
		require.ErrorContains(t, err, "MODEL_CAPACITY_EXHAUSTED")
		require.Contains(t, writer.Body.String(), `"type":"error"`)
		require.NotContains(t, writer.Body.String(), `"success":true`)
		require.LessOrEqual(t, upstream.callIdx, 4, "Connection tests must not spend 60 attempts on an unavailable model")
		require.LessOrEqual(t, time.Since(started), 3*time.Second)
		modelCapacityExhaustedMu.RLock()
		_, changed := modelCapacityExhaustedUntil[antigravityCapacityKey(account.ID, model)]
		modelCapacityExhaustedMu.RUnlock()
		require.False(t, changed, "Administrative probes must not modify live gateway cooldown")
	})
}

func TestAntigravityAccountTestCancelsUpstreamWhenClientLeaves(t *testing.T) {
	for _, failedWrite := range []bool{false, true} {
		t.Run(map[bool]string{false: "request_canceled", true: "heartbeat_write_failed"}[failedWrite], func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				upstreamCanceled := false
				upstream := &queuedHTTPUpstreamStub{
					onCall: func(req *http.Request, _ *queuedHTTPUpstreamStub) {
						<-req.Context().Done()
						upstreamCanceled = true
					},
					errors: []error{context.Canceled},
				}
				svc := &AccountTestService{antigravityGatewayService: &AntigravityGatewayService{
					tokenProvider: &AntigravityTokenProvider{}, httpUpstream: upstream,
				}}
				writer := &antigravityTimedTestWriter{ResponseRecorder: httptest.NewRecorder(), failHeartbeat: failedWrite}
				c, _ := gin.CreateTestContext(writer)
				c.Request = httptest.NewRequest(http.MethodPost, "/test", nil).WithContext(ctx)
				if !failedWrite {
					time.AfterFunc(time.Second, cancel)
				}
				_, err := svc.runAntigravityConnectionTest(c, newAntigravityCompatAccount(AccountTypeOAuth), "claude-sonnet-4-6", "")
				require.Error(t, err)
				if failedWrite {
					require.True(t, errors.Is(err, io.ErrClosedPipe))
				} else {
					require.ErrorIs(t, err, context.Canceled)
				}
				synctest.Wait()
				require.True(t, upstreamCanceled)
				require.Equal(t, 1, upstream.callCount)
			})
		})
	}
}

func TestAntigravityGatewayCapacityRetryBudgetIsBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const model = "test-capacity-live-gateway"
		defer func() {
			modelCapacityExhaustedMu.Lock()
			delete(modelCapacityExhaustedUntil, antigravityCapacityKey(3757, model))
			modelCapacityExhaustedMu.Unlock()
		}()
		body := `{"error":{"code":503,"message":"No capacity available","status":"UNAVAILABLE","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"MODEL_CAPACITY_EXHAUSTED","metadata":{"model":"` + model + `"}}]}}`
		upstream := &mockSmartRetryUpstream{
			responses: []*http.Response{{StatusCode: http.StatusServiceUnavailable, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}},
			errors:    []error{nil}, repeatLast: true,
		}
		svc := &AntigravityGatewayService{}
		result, err := svc.antigravityRetryLoop(antigravityRetryLoopParams{
			ctx: context.Background(), account: newAntigravityCompatAccount(AccountTypeOAuth),
			httpUpstream: upstream, handleError: testConnectionHandleError,
			accessToken: "test-token", action: "streamGenerateContent", body: []byte(`{}`),
		})
		require.NoError(t, err)
		require.Equal(t, http.StatusServiceUnavailable, result.resp.StatusCode)
		_ = result.resp.Body.Close()
		require.Equal(t, 3, upstream.callIdx, "one initial attempt and at most two capacity retries")
	})
}

func TestAntigravityAccountTestReportsQuotaDuringCapacityRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const model = "test-capacity-to-quota"
		capacity := `{"error":{"code":503,"message":"No capacity available","status":"UNAVAILABLE","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"MODEL_CAPACITY_EXHAUSTED","metadata":{"model":"` + model + `"}}]}}`
		quota := `{"error":{"code":429,"message":"Quota exhausted","status":"RESOURCE_EXHAUSTED","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"QUOTA_EXHAUSTED","metadata":{"model":"` + model + `"}}]}}`
		upstream := &mockSmartRetryUpstream{
			responses: []*http.Response{
				{StatusCode: 503, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(capacity))},
				{StatusCode: 429, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(quota))},
			}, errors: []error{nil, nil}, repeatLast: true,
		}
		account := newAntigravityCompatAccount(AccountTypeOAuth)
		account.Credentials["model_mapping"] = map[string]any{model: model}
		svc := &AntigravityGatewayService{tokenProvider: &AntigravityTokenProvider{}, httpUpstream: upstream}
		_, err := svc.TestConnection(context.Background(), account, model)
		require.ErrorContains(t, err, "429")
		require.NotContains(t, err.Error(), "503")
		require.ErrorContains(t, err, "QUOTA_EXHAUSTED")
		require.Equal(t, 2, upstream.callIdx, "Do not retry a definitive quota error as model capacity")
	})
}
