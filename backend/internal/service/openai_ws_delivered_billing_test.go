//go:build unit

package service

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestHTTPToWSDeliveredBilling(t *testing.T) {
	const failed = `{"type":"response.failed","response":{"id":"resp_failure","status":"failed","model":"gpt-5","error":{"code":"server_error"},"usage":{"input_tokens":50,"output_tokens":40},"output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"hello world"}]}]}}`
	const bare = `{"type":"error","error":{"code":"server_error","message":"upstream error"}}`
	text := []byte(`{"type":"response.output_text.delta","delta":"hello world"}`)
	for _, tc := range []struct {
		name           string
		stream, refuse bool
		terminal       string
	}{
		{"streamed", true, false, failed},
		{"flush rejected", true, true, failed},
		{"bare failure", true, false, bare},
		{"buffered output", false, false, failed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			var writer http.ResponseWriter = rec
			if tc.refuse {
				writer = failSecondTextFlush{rec}
			}
			c, _ := gin.CreateTestContext(writer)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			c.Request.Header.Set("User-Agent", "codex_cli_rs/0.98.0")
			cfg := newOpenAIWSV2TestConfig()
			cfg.Gateway.OpenAIWS.EventFlushBatchSize = 1
			cfg.Gateway.OpenAIWS.MinIdlePerAccount = 0
			conn := &openAIWSCaptureConn{events: [][]byte{text}}
			if tc.refuse {
				conn.events = append(conn.events, []byte(`{"type":"response.output_text.delta","delta":"not-delivered"}`))
			}
			conn.events = append(conn.events, []byte(tc.terminal))
			pool := newOpenAIWSConnPool(cfg)
			t.Cleanup(pool.Close)
			pool.setClientDialerForTest(&openAIWSCaptureDialer{conn: conn})
			svc := &OpenAIGatewayService{cfg: cfg, httpUpstream: &httpUpstreamRecorder{}, cache: &stubGatewayCache{},
				openaiWSResolver: NewOpenAIWSProtocolResolver(cfg), toolCorrector: NewCodexToolCorrector(), openaiWSPool: pool}
			account := &Account{ID: 7, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Concurrency: 1,
				Credentials: map[string]any{"api_key": "fixture"}, Extra: map[string]any{"responses_websockets_v2_enabled": true}}
			result, err := svc.Forward(context.Background(), c, account, []byte(fmt.Sprintf(`{"model":"gpt-5","stream":%t,"input":"hi"}`, tc.stream)))
			if tc.terminal == bare {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			require.True(t, result.HasFailedDeliveryReceipt())
			require.NotEmpty(t, result.RequestID)
			require.Equal(t, 2, result.failedDelivery.outputTokens)
			if tc.terminal != bare {
				require.Equal(t, 40, result.Usage.OutputTokens)
			}
		})
	}
}

func TestNativeWSDeliveredBilling(t *testing.T) {
	const create = `{"type":"response.create","model":"gpt-5","input":"hi"}`
	for _, mode := range []string{"raw", OpenAIWSIngressModePassthrough, OpenAIWSIngressModeCtxPool} {
		t.Run(mode, func(t *testing.T) {
			results := make(chan *OpenAIForwardResult, 8)
			hooks := func(*gin.Context) *OpenAIWSIngressHooks {
				return &OpenAIWSIngressHooks{InitialRequestModel: "gpt-5", AfterTurn: func(_ int, r *OpenAIForwardResult, _ error) { results <- r }}
			}
			var client *coderws.Conn
			var sendUp func(string)
			var ended <-chan error
			ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
			defer cancel()
			if mode == "raw" {
				h := startRawRelayWS(t, nil, nil, create, func(_ *rawRelayWSHookLog, c *gin.Context) *OpenAIWSIngressHooks { return hooks(c) })
				client, ended = h.client, h.serverErr
				require.NotEmpty(t, rawRelayRecv(t, h.upstream.frames))
				up := rawRelayRecv(t, h.upstream.conns)
				sendUp = func(s string) { h.send(t, up, s) }
			} else {
				up := newStagedPassthroughConn()
				cfg, account := passthroughLifecycleConfig(), passthroughLifecycleAccount()
				cfg.Gateway.OpenAIWS.MinIdlePerAccount = 0
				account.Extra["openai_apikey_responses_websockets_v2_mode"] = mode
				svc := newPassthroughLifecycleService(cfg, up)
				if mode == OpenAIWSIngressModeCtxPool {
					pool := newOpenAIWSConnPool(cfg)
					pool.setClientDialerForTest(&stagedPassthroughDialer{conn: up})
					svc.openaiWSPool = pool
					t.Cleanup(pool.Close)
				}
				srv, done := startPassthroughLifecycleServerWithHooks(t, ctx, svc, account, hooks)
				defer srv.Close()
				ended, client = done, dialPassthroughLifecycleClientWithPayload(t, srv, create)
				defer client.CloseNow()
				sendUp = up.Send
			}
			readBack := func(frame string) {
				t.Helper()
				sendUp(frame)
				_, got, err := client.Read(ctx)
				require.NoError(t, err)
				require.Equal(t, gjson.Get(frame, "type").Str, gjson.GetBytes(got, "type").Str)
				require.Equal(t, gjson.Get(frame, "delta").Str, gjson.GetBytes(got, "delta").Str)
			}
			for i, want := range []int{2, 0, -1} {
				if i != 0 {
					require.NoError(t, client.Write(ctx, coderws.MessageText, []byte(create)))
				}
				id := fmt.Sprintf("resp_ws_qa_%d", i)
				readBack(`{"type":"response.created","response":{"id":"` + id + `","model":"gpt-5"}}`)
				if want != 0 {
					readBack(`{"type":"response.output_text.delta","delta":"hello world"}`)
				}
				readBack(`{"type":"response.reasoning_summary_text.delta","delta":"not part of the visible answer"}`)
				terminal := `{"type":"response.failed","response":{"id":"` + id + `","status":"failed","error":{"code":"server_error"},"usage":{"input_tokens":50,"output_tokens":40}}}`
				if want < 0 {
					terminal = `{"type":"response.completed","response":{"id":"` + id + `","status":"completed","usage":{"input_tokens":50,"output_tokens":40}}}`
				}
				readBack(terminal)
				r := rawRelayRecv(t, results)
				require.NotNil(t, r)
				require.Equal(t, id, r.RequestID)
				require.Equal(t, 40, r.Usage.OutputTokens)
				if want < 0 {
					require.False(t, r.HasFailedDeliveryReceipt())
					continue
				}
				require.True(t, r.HasFailedDeliveryReceipt())
				require.Equal(t, want, r.failedDelivery.outputTokens)
				logs, ledger := &openAIRecordUsageLogRepoStub{}, &openAIRecordUsageBillingRepoStub{}
				billing := newOpenAIRecordUsageServiceWithBillingRepoForTest(logs, ledger, nil, nil, nil)
				for _, sub := range []bool{false, true} {
					in := &OpenAIRecordUsageInput{Result: r, APIKey: &APIKey{ID: 11, Group: &Group{}}, User: &User{ID: 5},
						Account: &Account{ID: 9, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Extra: map[string]any{"quota_limit": 100.0}}}
					if sub {
						in.APIKey.Group.SubscriptionType = SubscriptionTypeSubscription
						in.Subscription = &UserSubscription{ID: 31}
					}
					require.NoError(t, billing.RecordUsage(ctx, in))
					require.Positive(t, logs.lastLog.OutputCost)
					expected := logs.lastLog.OutputCost * 1.1 * float64(want) / 40
					if sub {
						require.InDelta(t, expected, ledger.lastCmd.SubscriptionCost, 1e-12)
						require.Zero(t, ledger.lastCmd.BalanceCost)
					} else {
						require.InDelta(t, expected, ledger.lastCmd.BalanceCost, 1e-12)
					}
					require.Greater(t, ledger.lastCmd.AccountQuotaCost, expected)
				}
			}
			_ = client.Close(coderws.StatusNormalClosure, "done")
			_ = rawRelayRecv(t, ended)
			require.Empty(t, results)
		})
	}
}
