//go:build unit

package handler

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type deliveryDebitRecorder struct {
	service.UsageBillingRepository
	cmds map[string]*service.UsageBillingCommand
}

func (r *deliveryDebitRecorder) Apply(_ context.Context, cmd *service.UsageBillingCommand) (*service.UsageBillingApplyResult, error) {
	if existing := r.cmds[cmd.RequestID]; existing != nil {
		if existing.RequestFingerprint != cmd.RequestFingerprint {
			return nil, service.ErrUsageBillingRequestConflict
		}
		return &service.UsageBillingApplyResult{}, nil
	}
	r.cmds[cmd.RequestID] = cmd
	return &service.UsageBillingApplyResult{Applied: true}, nil
}

type geminiFailedDeliveryUpstream struct {
	service.HTTPUpstream
	calls     int
	wire      string
	failFirst bool
	accounts  []int64
}

func (u *geminiFailedDeliveryUpstream) Do(_ *http.Request, _ string, accountID int64, _ int) (*http.Response, error) {
	u.calls++
	u.accounts = append(u.accounts, accountID)
	if u.failFirst && u.calls == 1 {
		return nil, io.ErrUnexpectedEOF
	}
	return &http.Response{StatusCode: 200, Header: http.Header{"X-Request-Id": {"partial-replay"}}, Body: io.NopCloser(strings.NewReader(u.wire))}, nil
}

func TestGeminiCompatFailedDeliveryQueueOverflow(t *testing.T) {
	const text = `data: {"candidates":[{"content":{"role":"model","parts":[{"text":"partial"}]}}],"usageMetadata":{"promptTokenCount":20,"candidatesTokenCount":3}}` + "\n\n"
	const failure = `data: {"error":{"code":503,"message":"upstream failed"},"usageMetadata":{"promptTokenCount":20,"candidatesTokenCount":45}}` + "\n\n"
	for _, path := range []string{"/v1/chat/completions", "/v1/responses"} {
		for _, policy := range []string{config.UsageRecordOverflowPolicyDrop, config.UsageRecordOverflowPolicySample} {
			t.Run(path+"/"+policy, func(t *testing.T) {
				debits := &deliveryDebitRecorder{cmds: make(map[string]*service.UsageBillingCommand)}
				e := newCachedBillingEnvWithRepo(t, debits, 10, 900)
				u := &geminiFailedDeliveryUpstream{wire: text + failure}
				e.h.cfg = &config.Config{}
				e.h.geminiCompatService = service.NewGeminiMessagesCompatService(nil, nil, nil, nil, nil, nil, u, nil, e.h.cfg)
				pool := service.NewUsageRecordWorkerPoolWithOptions(service.UsageRecordWorkerPoolOptions{
					WorkerCount: 1, QueueSize: 1, TaskTimeout: time.Minute,
					OverflowPolicy: policy, OverflowSamplePercent: 1,
				})
				e.h.usageRecordWorkerPool = pool
				started, unblock := make(chan struct{}), make(chan struct{})
				t.Cleanup(func() { close(unblock); pool.Stop() })
				require.Equal(t, service.UsageRecordSubmitModeEnqueued, pool.Submit(func(context.Context) {
					close(started)
					<-unblock
				}))
				<-started
				noop := func(context.Context) {}
				require.Equal(t, service.UsageRecordSubmitModeEnqueued, pool.Submit(noop))
				if policy == config.UsageRecordOverflowPolicySample {
					// Consume the first (sampled) overflow so the receipt hits a drop.
					require.Equal(t, service.UsageRecordSubmitModeSync, pool.Submit(noop))
				}
				body, call := `{"model":"gemini-2.5-pro","stream":true,"input":"hi"}`, e.h.Responses
				if path == "/v1/chat/completions" {
					body, call = `{"model":"gemini-2.5-pro","stream":true,"messages":[{"role":"user","content":"hi"}]}`, e.h.ChatCompletions
				}
				r := e.serve(http.MethodPost, path, body, nil, call)
				require.Contains(t, r.Body.String(), "partial")
				require.Equal(t, 1, u.calls)
				require.EqualValues(t, 1, pool.Stats().DroppedQueueFull)
				require.Len(t, e.usage.totals(), 1)
				require.Equal(t, 45, e.usage.first().OutputTokens)
				require.InDelta(t, 0.00003, e.usage.first().ActualCost, 1e-12)
				require.Len(t, debits.cmds, 1)
			})
		}
	}
}

func TestGeminiV1BetaRetryBillsOnlySuccessfulAttempt(t *testing.T) {
	const wire = "data: {\"choices\":[{\"delta\":{\"content\":\"answer\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":0,\"completion_tokens\":3}}\n\ndata: [DONE]\n\n"
	u := &geminiFailedDeliveryUpstream{wire: wire, failFirst: true}
	debits := &deliveryDebitRecorder{cmds: make(map[string]*service.UsageBillingCommand)}
	e := newCachedBillingEnvWithRepo(t, debits, 10, 900, 901)
	e.h.maxAccountSwitchesGemini = 1
	for _, account := range e.accounts {
		account.Credentials["api_protocol"] = service.APIProtocolChatCompletions
		account.Credentials["base_url"] = "https://replay.invalid/v1"
	}
	e.h.geminiCompatService = service.NewGeminiMessagesCompatService(nil, nil, nil, nil, nil, nil, u, nil, &config.Config{})
	const action = "/gemini-2.5-pro:streamGenerateContent"
	r := e.serve(http.MethodPost, "/v1beta/models"+action, `{"contents":[{"parts":[{"text":"ping"}]}]}`,
		gin.Params{{Key: "modelAction", Value: action}}, e.h.GeminiV1BetaModels)
	require.Equal(t, http.StatusOK, r.Code, r.Body.String())
	require.Contains(t, r.Body.String(), `"text":"answer"`)
	require.NotContains(t, r.Body.String(), `"error":`)
	require.Len(t, u.accounts, 2)
	require.NotEqual(t, u.accounts[0], u.accounts[1])
	require.Len(t, e.waitForUsage(t, 1), 1)
	require.Len(t, debits.cmds, 1)
	require.Equal(t, u.accounts[1], e.usage.first().AccountID)
	require.InDelta(t, 0.00003, debits.cmds["partial-replay"].BalanceCost, 1e-12)
}

func TestGeminiV1BetaRecordsPartialFailureOnce(t *testing.T) {
	const fail = "event: response.failed\ndata: {\"response\":{\"status\":\"failed\",\"usage\":{\"input_tokens\":5,\"output_tokens\":40}}}\n\n"
	for _, tc := range []struct {
		name, before string
		tokens       int
		status       int
	}{
		{"no answer", "", 0, http.StatusBadGateway},
		{"verified upstream tokens only", `data: {"choices":[{"delta":{"content":"part one"},"logprobs":{"content":[{"token":"part"},{"token":" one"}]}}]}` + "\n\n", 2, http.StatusOK},
		{"unrelated token list", `data: {"choices":[{"delta":{"content":"part one"},"logprobs":{"content":[{"token":"different"}]}}]}` + "\n\n", 0, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			debits := &deliveryDebitRecorder{cmds: make(map[string]*service.UsageBillingCommand)}
			e := newCachedBillingEnvWithRepo(t, debits, 10, 900)
			e.accounts[900].Credentials["api_protocol"] = service.APIProtocolChatCompletions
			e.accounts[900].Credentials["base_url"] = "https://replay.invalid/v1"
			u := &geminiFailedDeliveryUpstream{wire: tc.before + fail}
			e.h.geminiCompatService = service.NewGeminiMessagesCompatService(nil, nil, nil, nil, nil, nil, u, nil, &config.Config{})
			const action = "/gemini-2.5-pro:streamGenerateContent"
			r := e.serve(http.MethodPost, "/v1beta/models"+action, `{"contents":[{"parts":[{"text":"ping"}]}]}`,
				gin.Params{{Key: "modelAction", Value: action}}, e.h.GeminiV1BetaModels)
			require.Equal(t, tc.status, r.Code, r.Body.String())
			require.Equal(t, 1, strings.Count(r.Body.String(), `"error":`))
			require.Equal(t, 1, u.calls)
			require.Len(t, e.waitForUsage(t, 1), 1)
			log := e.usage.first()
			require.Equal(t, 40, log.OutputTokens)
			require.InDelta(t, float64(tc.tokens)*0.00001, log.ActualCost, 1e-12)
			require.Greater(t, log.TotalCost, log.ActualCost)
			require.Len(t, debits.cmds, 1)
			require.InDelta(t, log.ActualCost, debits.cmds["partial-replay"].BalanceCost, 1e-12)
			e.serve(http.MethodPost, "/v1beta/models"+action, `{"contents":[{"parts":[{"text":"ping"}]}]}`,
				gin.Params{{Key: "modelAction", Value: action}}, e.h.GeminiV1BetaModels)
			require.Len(t, debits.cmds, 1, "the same upstream replay must keep its settlement key")
		})
	}
}
