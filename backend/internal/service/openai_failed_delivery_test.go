//go:build unit

package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestOpenAIResponsesNativeFailedDelivery(t *testing.T) {
	frame := func(s string) string { return "data: " + s + "\n\n" }
	text := frame(`{"type":"response.output_text.delta","delta":"hello world"}`)
	hidden := frame(`{"type":"response.reasoning_summary_text.delta","delta":"not billable"}`)
	fail := frame(`{"type":"response.failed","response":{"status":"failed","error":{"code":"server_error","message":"server error"},"usage":{"input_tokens":60,"output_tokens":40}}}`)
	for _, mode := range []string{"normal", "passthrough"} {
		for _, tc := range []struct {
			name, wire         string
			refuseFlush, retry bool
			want               int
		}{
			{"delivered text", hidden + text + fail, false, false, 2},
			{"second flush failed", text + strings.ReplaceAll(text, "hello world", "not-delivered") + fail, true, false, 2},
			{"reasoning only", hidden + fail, false, false, 0},
			{"retry before delivery", fail, false, true, 0},
		} {
			t.Run(mode+"/"+tc.name, func(t *testing.T) {
				var writer http.ResponseWriter = httptest.NewRecorder()
				if tc.refuseFlush {
					writer = failSecondTextFlush{httptest.NewRecorder()}
				}
				c, _ := gin.CreateTestContext(writer)
				body := []byte(`{"model":"gpt-5","input":"hi","stream":true}`)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(string(body)))
				up := &httpUpstreamRecorder{resp: &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(tc.wire))}}
				s := newOpenAIRejectedFieldTestService(up)
				account := &Account{ID: 7, Type: AccountTypeAPIKey, Platform: PlatformOpenAI, Credentials: map[string]any{"api_key": "fixture-key"}, Extra: map[string]any{"quota_limit": 100.0}}
				account.Extra["openai_passthrough"] = mode == "passthrough"
				result, err := s.Forward(c.Request.Context(), c, account, body)
				require.Error(t, err)
				require.Len(t, up.requests, 1)
				if tc.retry {
					var retry *UpstreamFailoverError
					require.ErrorAs(t, err, &retry)
					require.Nil(t, result)
					return
				}
				require.NotNil(t, result, err.Error())
				require.NotNil(t, result.failedDelivery)
				require.Equal(t, tc.want, result.failedDelivery.outputTokens)
				require.Equal(t, 40, result.Usage.OutputTokens)
				require.NotEmpty(t, result.RequestID)
				logs, ledger := &openAIRecordUsageLogRepoStub{}, &openAIRecordUsageBillingRepoStub{}
				billing := newOpenAIRecordUsageServiceWithBillingRepoForTest(logs, ledger, nil, nil, nil)
				for _, sub := range []bool{false, true} {
					in := &OpenAIRecordUsageInput{Result: result, APIKey: &APIKey{ID: 11, Group: &Group{}}, User: &User{ID: 5}, Account: account}
					if sub {
						in.Subscription = &UserSubscription{ID: 31}
						in.APIKey.Group.SubscriptionType = SubscriptionTypeSubscription
					}
					require.NoError(t, billing.RecordUsage(context.Background(), in))
					require.Positive(t, logs.lastLog.OutputCost)
					want := logs.lastLog.OutputCost * 1.1 * float64(tc.want) / 40
					require.InDelta(t, want, logs.lastLog.ActualCost, 1e-12)
					require.Greater(t, ledger.lastCmd.AccountQuotaCost, want)
					if sub {
						require.InDelta(t, want, ledger.lastCmd.SubscriptionCost, 1e-12)
						require.Zero(t, ledger.lastCmd.BalanceCost)
					} else {
						require.InDelta(t, want, ledger.lastCmd.BalanceCost, 1e-12)
						require.Zero(t, ledger.lastCmd.SubscriptionCost)
					}
				}
			})
		}
	}
}

func TestWSHTTPBridgeFailedDelivery(t *testing.T) {
	text := `{"type":"response.output_text.delta","delta":"hello world"}`
	fail := `{"type":"response.failed","response":{"status":"failed","error":{"code":"server_error","message":"internal failure"},"usage":{"input_tokens":60,"output_tokens":40}}}`
	bare := `{"type":"error","error":{"code":"server_error","message":"internal failure"}}`
	success := `{"type":"response.completed","response":{"status":"completed","usage":{"input_tokens":60,"output_tokens":40}}}`
	for _, tc := range []struct {
		name        string
		messages    []string
		closeOnText int
		want        int
	}{
		{"flushed", []string{text, fail}, 0, 2},
		{"second socket write refused", []string{text, text, fail}, 2, 2},
		{"first socket write refused", []string{text, fail}, 1, 0},
		{"hidden", []string{`{"type":"response.reasoning_summary_text.delta","delta":"hidden"}`, fail}, 0, 0},
		{"bare error at eof", []string{text, bare}, 0, 2},
		{"bare error superseded by success", []string{text, bare, success}, 0, -1},
		{"successful completion", []string{text, success}, 0, -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wire := "data: " + strings.Join(tc.messages, "\n\ndata: ") + "\n\n"
			up := &httpUpstreamRecorder{resp: &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(wire))}}
			s := newOpenAIRejectedFieldTestService(up)
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodGet, "/v1/responses", nil)
			a := &Account{ID: 11, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Concurrency: 1}
			body := []byte(`{"type":"response.create","model":"gpt-5","input":"hi"}`)
			writes := 0
			result, err := s.proxyOpenAIWSHTTPBridgeTurn(context.Background(), c, a, "fixture", body, len(body), "gpt-5", "", "", "", "", 2, nil, func(message []byte) error {
				if strings.Contains(string(message), `"response.output_text.delta"`) {
					writes++
					if writes == tc.closeOnText {
						return io.EOF
					}
				}
				return nil
			})
			require.NotNil(t, result, "%v", err)
			if tc.want < 0 {
				require.NoError(t, err)
				require.Nil(t, result.failedDelivery)
				return
			}
			require.NotNil(t, result.failedDelivery)
			require.Equal(t, tc.want, result.failedDelivery.outputTokens)
			require.NotEmpty(t, result.RequestID)
			if tc.messages[len(tc.messages)-1] == fail {
				require.Equal(t, 40, result.Usage.OutputTokens)
				logs, ledger := &openAIRecordUsageLogRepoStub{}, &openAIRecordUsageBillingRepoStub{}
				billing := newOpenAIRecordUsageServiceWithBillingRepoForTest(logs, ledger, nil, nil, nil)
				in := &OpenAIRecordUsageInput{Result: result, APIKey: &APIKey{ID: 11, Group: &Group{}}, User: &User{ID: 5}, Account: a}
				require.NoError(t, billing.RecordUsage(context.Background(), in))
				require.Positive(t, logs.lastLog.OutputCost)
				require.InDelta(t, logs.lastLog.OutputCost*1.1*float64(tc.want)/40, ledger.lastCmd.BalanceCost, 1e-12)
			}
		})
	}
}

func TestConvertedMessagesFailedDelivery(t *testing.T) {
	frame := func(s string) string { return "data: " + s + "\n\n" }
	text := frame(`{"type":"response.output_text.delta","delta":"hello world"}`)
	done := frame(`{"type":"response.output_text.done","text":"hello world"}`)
	hidden := frame(`{"type":"response.output_item.added","output_index":0,"item":{"id":"rs_1","type":"reasoning"}}`) +
		frame(`{"type":"response.reasoning_summary_text.delta","delta":"private thought"}`)
	fail := frame(`{"type":"response.failed","response":{"error":{"code":"server_error","message":"server error"},"usage":{"input_tokens":60,"output_tokens":40}}}`)
	for _, tc := range []struct {
		name, wire string
		want       int
	}{
		{"visible", text + fail, 2},
		{"only done", done + fail, 2},
		{"done repeats delta", text + done + fail, 2},
		{"short first text write", text + fail, 0},
		{"second flush fails", text + strings.ReplaceAll(text, "hello world", "not-delivered") + fail, 2},
		{"only thinking", hidden + fail, 0},
		{"before output", fail, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var w http.ResponseWriter = httptest.NewRecorder()
			if tc.name == "second flush fails" {
				w = failSecondTextFlush{httptest.NewRecorder()}
			}
			c, _ := gin.CreateTestContext(w)
			if tc.name == "short first text write" {
				c.Writer = shortAnthropicWriter{c.Writer}
			}
			body := []byte(`{"model":"gpt-5","messages":[{"role":"user","content":"hi"}],"max_tokens":64,"stream":true}`)
			c.Request = httptest.NewRequest("POST", "/v1/messages", strings.NewReader(string(body)))
			up := &httpUpstreamRecorder{resp: &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(preContentCreatedFrame + tc.wire))}}
			s := newOpenAIRejectedFieldTestService(up)
			account := rawChatCompletionsTestAccount()
			s.cfg = rawChatCompletionsTestConfig()
			account.Extra = map[string]any{"quota_limit": 100.0}
			result, err := s.ForwardAsAnthropic(context.Background(), c, account, body, "", "")
			require.Error(t, err)
			require.Len(t, up.requests, 1)
			if tc.name == "before output" {
				var retry *UpstreamFailoverError
				require.ErrorAs(t, err, &retry)
				require.False(t, result.HasFailedDeliveryReceipt())
				require.False(t, c.Writer.Written())
				return
			}
			require.True(t, result.HasFailedDeliveryReceipt(), "%v", err)
			require.NotEmpty(t, result.RequestID)
			logs, ledger := &openAIRecordUsageLogRepoStub{}, &openAIRecordUsageBillingRepoStub{}
			billing := newOpenAIRecordUsageServiceWithBillingRepoForTest(logs, ledger, nil, nil, nil)
			for _, sub := range []bool{false, true} {
				in := &OpenAIRecordUsageInput{Result: result, Account: account, User: &User{ID: 5}, APIKey: &APIKey{ID: 11, Group: &Group{}}}
				if sub {
					in.Subscription = &UserSubscription{ID: 31}
					in.APIKey.Group.SubscriptionType = SubscriptionTypeSubscription
				}
				require.NoError(t, billing.RecordUsage(context.Background(), in))
				require.Equal(t, 40, logs.lastLog.OutputTokens)
				require.Positive(t, logs.lastLog.OutputCost)
				want := logs.lastLog.OutputCost * 1.1 * float64(tc.want) / 40
				require.InDelta(t, want, logs.lastLog.ActualCost, 1e-12)
				if sub {
					require.InDelta(t, want, ledger.lastCmd.SubscriptionCost, 1e-12)
					require.Zero(t, ledger.lastCmd.BalanceCost)
				} else {
					require.InDelta(t, want, ledger.lastCmd.BalanceCost, 1e-12)
					require.Zero(t, ledger.lastCmd.SubscriptionCost)
				}
			}
		})
	}
}

func TestOpenAIChatFailedDelivery(t *testing.T) {
	const text = "data: {\"type\":\"response.output_text.delta\",\"delta\":\"hello world\"}\n\n"
	const failure = "data: {\"type\":\"response.failed\",\"response\":{\"status\":\"failed\",\"error\":{\"code\":\"server_error\",\"message\":\"server error\"},\"usage\":{\"input_tokens\":60,\"output_tokens\":40}}}\n\n"
	for _, tc := range []struct {
		name, model, wire string
		want              int
	}{
		{"visible", "gpt-4o", text + failure, 2},
		{"second flush fails", "gpt-4o", text + strings.Replace(text, "hello world", "not-delivered", 1) + failure, 2},
		{"unknown tokenizer", "customer-alias", text + failure, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var writer http.ResponseWriter = httptest.NewRecorder()
			if tc.name == "second flush fails" {
				writer = failSecondTextFlush{httptest.NewRecorder()}
			}
			c, _ := gin.CreateTestContext(writer)
			c.Request = httptest.NewRequest("POST", "/v1/chat/completions", nil)
			resp := &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(tc.wire))}
			resp.Header.Set("X-Request-Id", "failed-local")
			logs, ledger := &openAIRecordUsageLogRepoStub{}, &openAIRecordUsageBillingRepoStub{}
			s := newOpenAIRecordUsageServiceWithBillingRepoForTest(logs, ledger, nil, nil, nil)
			account := &Account{ID: 7, Type: AccountTypeAPIKey, Platform: PlatformOpenAI, Extra: map[string]any{"quota_limit": 100.0}}
			result, err := s.handleChatStreamingResponse(resp, c, account, tc.model, "gpt-5", tc.model, time.Now(), 0)
			require.Error(t, err)
			require.NotNil(t, result)
			require.NotNil(t, result.failedDelivery)
			require.Equal(t, tc.want, result.failedDelivery.outputTokens)
			require.Equal(t, 40, result.Usage.OutputTokens)
			for _, sub := range []bool{false, true} {
				in := &OpenAIRecordUsageInput{Result: result, APIKey: &APIKey{ID: 11, Group: &Group{}}, User: &User{ID: 5}, Account: account}
				if sub {
					in.APIKey.Group.SubscriptionType = SubscriptionTypeSubscription
					in.Subscription = &UserSubscription{ID: 31}
				}
				require.NoError(t, s.RecordUsage(context.Background(), in))
				require.Positive(t, logs.lastLog.OutputCost)
				want := logs.lastLog.OutputCost * 1.1 * float64(tc.want) / 40
				require.InDelta(t, want, logs.lastLog.ActualCost, 1e-12)
				require.Greater(t, ledger.lastCmd.AccountQuotaCost, want)
				if sub {
					require.Zero(t, ledger.lastCmd.BalanceCost)
					require.InDelta(t, want, ledger.lastCmd.SubscriptionCost, 1e-12)
				} else {
					require.InDelta(t, want, ledger.lastCmd.BalanceCost, 1e-12)
					require.Zero(t, ledger.lastCmd.SubscriptionCost)
				}
			}
		})
	}
	for _, code := range []string{"invalid_request_error", "content_filter", "cancelled", "permission_error"} {
		require.False(t, openAIExplicitProviderFailure([]byte(`{"error":{"code":"`+code+`"}}`)))
	}
	t.Run("no delivery before retry", func(t *testing.T) {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest("POST", "/v1/chat/completions", nil)
		s := newOpenAIRecordUsageServiceWithBillingRepoForTest(nil, nil, nil, nil, nil)
		result, err := s.handleChatStreamingResponse(&http.Response{Header: http.Header{}, Body: io.NopCloser(strings.NewReader(failure))},
			c, &Account{ID: 7, Platform: PlatformOpenAI}, "gpt-4o", "gpt-5", "gpt-4o", time.Now(), 0)
		var retry *UpstreamFailoverError
		require.ErrorAs(t, err, &retry)
		require.Nil(t, result)
	})
	t.Run("missing upstream usage", func(t *testing.T) {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest("POST", "/v1/chat/completions", nil)
		logs, ledger := &openAIRecordUsageLogRepoStub{}, &openAIRecordUsageBillingRepoStub{}
		s := newOpenAIRecordUsageServiceWithBillingRepoForTest(logs, ledger, nil, nil, nil)
		account := &Account{ID: 7, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
		wire := text + strings.Replace(failure, `,"usage":{"input_tokens":60,"output_tokens":40}`, "", 1)
		result, err := s.handleChatStreamingResponse(&http.Response{Header: http.Header{}, Body: io.NopCloser(strings.NewReader(wire))},
			c, account, "gpt-4o", "gpt-5", "gpt-4o", time.Now(), 0)
		require.Error(t, err)
		require.NotNil(t, result)
		require.NotEmpty(t, result.RequestID)
		require.NoError(t, s.RecordUsage(context.Background(), &OpenAIRecordUsageInput{Result: result, Account: account,
			APIKey: &APIKey{ID: 11}, User: &User{ID: 5}}))
		want := expectedOpenAICost(t, s, "gpt-5", OpenAIUsage{OutputTokens: 2}, 1.1)
		require.Positive(t, want.ActualCost)
		require.InDelta(t, want.ActualCost, ledger.lastCmd.BalanceCost, 1e-12)
		require.Zero(t, logs.lastLog.OutputTokens)
		require.Zero(t, ledger.lastCmd.AccountQuotaCost)
	})
}
