//go:build unit

package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type shortAnthropicWriter struct{ gin.ResponseWriter }

type failSecondTextFlush struct{ *httptest.ResponseRecorder }

func (w failSecondTextFlush) FlushError() error {
	if strings.Contains(w.Body.String(), `"not-delivered"`) {
		return io.ErrClosedPipe
	}
	w.Flush()
	return nil
}

func (w shortAnthropicWriter) WriteString(s string) (int, error) {
	if strings.Contains(s, `"text_delta"`) {
		return w.ResponseWriter.WriteString(s[:len(s)/2])
	}
	return w.ResponseWriter.WriteString(s)
}

func TestAnthropicFailedDeliveryStreams(t *testing.T) {
	frame := func(body string) string { return "data: " + body + "\n\n" }
	start := frame(`{"type":"message_start","message":{"usage":{"input_tokens":60,"output_tokens":1}}}`)
	text := frame(`{"type":"content_block_delta","delta":{"type":"text_delta","text":"visible"}}`)
	hidden := frame(`{"type":"content_block_delta","delta":{"type":"thinking_delta","thinking":"hidden"}}`)
	snapshot := frame(`{"type":"message_delta","usage":{"output_tokens":4}}`)
	fail := frame(`{"type":"error","error":{"type":"api_error"},"usage":{"output_tokens":40}}`)
	for _, mode := range []string{"native", "passthrough", "openai-native"} {
		for _, tc := range []struct {
			name, wire string
			proven     int
			shortWrite bool
		}{
			{"only start", start + fail, 0, false},
			{"metered text", start + text + snapshot + "event: error\n" + fail, 3, false},
			{"second text flush refused", start + text + snapshot + strings.Replace(text, "visible", "not-delivered", 1) + strings.Replace(snapshot, ":4", ":25", 1) + fail, 3, true},
			{"unmetered text", start + text + fail, 0, false},
			{"unattributable usage", start + text + hidden + snapshot + fail, 0, false},
			{"short write", start + text + snapshot + fail, 0, true},
			{"first write refused", start + text + snapshot + fail, 0, true},
			{"flush refused", start + text + snapshot + fail, 0, true},
		} {
			t.Run(mode+"/"+tc.name, func(t *testing.T) {
				svc := newMinimalGatewayService()
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
				if tc.name == "second text flush refused" {
					c, _ = gin.CreateTestContext(failSecondTextFlush{rec})
					c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
				} else if tc.name == "flush refused" {
					c, _ = gin.CreateTestContext(&responsesFlushErrorWriter{rec})
					c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
				} else if tc.name == "first write refused" {
					c.Writer = &failWriteResponseWriter{c.Writer}
				} else if tc.shortWrite {
					c.Writer = shortAnthropicWriter{c.Writer}
				}
				resp := &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(tc.wire))}
				var r *streamingResult
				var err error
				if mode == "native" {
					r, err = svc.handleStreamingResponse(context.Background(), resp, c, &Account{ID: 1}, time.Now(), "claude", "claude", false)
				} else if mode == "openai-native" {
					g := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig()}
					result, err := g.handleNativeAnthropicStreamingResponse(context.Background(), resp, c, nativeAnthropicTestAccount(), "gpt-5.1", "gpt-5.1", "kimi", nil, time.Now())
					require.Error(t, err)
					require.True(t, result.HasFailedDeliveryReceipt())
					require.NotEmpty(t, result.RequestID)
					require.Equal(t, tc.proven, result.failedDelivery.outputTokens)
					require.Equal(t, tc.shortWrite, result.ClientDisconnect)
					require.Equal(t, 60, result.Usage.InputTokens)
					require.Equal(t, 40, result.Usage.OutputTokens)
					if !tc.shortWrite {
						require.ErrorIs(t, err, ErrUpstreamStreamErrorDelivered)
						require.Equal(t, 1, strings.Count(rec.Body.String(), `"api_error"`))
					}
					logs := &openAIRecordUsageLogRepoStub{inserted: true}
					bills := &openAIRecordUsageBillingRepoStub{}
					b := newOpenAIRecordUsageServiceWithBillingRepoForTest(logs, bills, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, nil)
					group := &Group{ID: 14, RateMultiplier: 2, Platform: PlatformOpenAI}
					require.NoError(t, b.RecordUsage(context.Background(), &OpenAIRecordUsageInput{
						APIKey: &APIKey{ID: 16, GroupID: &group.ID, Group: group}, User: &User{ID: 17}, Account: nativeAnthropicTestAccount(), Result: result,
					}))
					require.NotNil(t, bills.lastCmd)
					require.True(t, bills.lastCmd.FailedDelivery)
					require.Positive(t, logs.lastLog.TotalCost)
					require.InDelta(t, logs.lastLog.OutputCost*2*float64(tc.proven)/40, bills.lastCmd.BalanceCost, 1e-8)
					return
				} else {
					r, err = svc.handleStreamingResponseAnthropicAPIKeyPassthrough(context.Background(), resp, c, &Account{ID: 1}, time.Now(), "claude")
					if !tc.shortWrite {
						require.ErrorIs(t, err, ErrUpstreamStreamErrorDelivered)
						require.Equal(t, 1, strings.Count(rec.Body.String(), `"api_error"`))
					}
				}
				require.Error(t, err)
				res := partialStreamUsageResult(c, resp, r, "claude", "claude", time.Now(), err)
				require.True(t, res.HasFailedDeliveryReceipt())
				require.NotEmpty(t, res.RequestID)
				require.Equal(t, 60, res.Usage.InputTokens)
				require.Equal(t, 40, res.Usage.OutputTokens)
				require.Equal(t, tc.proven, res.failedDelivery.outputTokens)
				require.Equal(t, tc.shortWrite, res.ClientDisconnect)
				require.Nil(t, partialStreamUsageResult(c, resp, r, "claude", "claude", time.Now(), &UpstreamFailoverError{}))
			})
		}
	}
	require.True(t, anthropicProviderFailed(`{"error":{"type":"rate_limit_error"}}`))
	for _, kind := range []string{"permission_error", "invalid_request_error", "content_filter", "cancelled"} {
		require.False(t, anthropicProviderFailed(`{"error":{"type":"`+kind+`"}}`))
	}
}

func TestAnthropicFailedFrameBeforeDelimiter(t *testing.T) {
	const wire = `data: {"type":"message_start","message":{"usage":{"input_tokens":60,"output_tokens":1}}}` + "\n\n" +
		`data: {"type":"content_block_delta","delta":{"type":"text_delta","text":"visible"}}` + "\n\n" +
		`data: {"type":"message_delta","usage":{"output_tokens":4}}` + "\n\n" +
		`data: {"type":"error","error":{"type":"api_error"},"usage":{"output_tokens":40}}` + "\n"
	for _, cause := range []error{io.ErrUnexpectedEOF, context.DeadlineExceeded} {
		t.Run(cause.Error(), func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
			resp := &http.Response{StatusCode: 200, Header: make(http.Header),
				Body: io.NopCloser(io.MultiReader(strings.NewReader(wire), iotest.ErrReader(cause)))}
			g := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig()}
			result, err := g.handleNativeAnthropicStreamingResponse(context.Background(), resp, c, nativeAnthropicTestAccount(),
				"alias", "alias", "claude", nil, time.Now())
			require.ErrorIs(t, err, cause)
			require.True(t, result.HasFailedDeliveryReceipt())
			require.Equal(t, 40, result.Usage.OutputTokens)
			require.Equal(t, 3, result.failedDelivery.outputTokens)
		})
	}
}

func TestAnthropicForwardFailedDeliverySettlement(t *testing.T) {
	const wire = "data: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":60,\"output_tokens\":1}}}\n\n" +
		"data: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"visible\"}}\n\n" +
		"data: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":4}}\n\n" +
		"event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"api_error\"},\"usage\":{\"output_tokens\":40}}\n\n"
	for _, passthrough := range []bool{false, true} {
		for _, subscription := range []bool{false, true} {
			ctx := context.Background()
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest("POST", "/v1/messages", nil)
			const model = "claude-sonnet-4"
			svc := newMinimalGatewayService()
			svc.httpUpstream = &anthropicHTTPUpstreamRecorder{resp: &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(wire))}}
			account := &Account{ID: 1, Platform: PlatformAnthropic, Type: AccountTypeAPIKey, Concurrency: 1,
				Credentials: map[string]any{"api_key": "offline"}, Extra: map[string]any{"anthropic_passthrough": passthrough}}
			body := NewRequestBodyRef([]byte(`{"model":"claude-sonnet-4","messages":[{"role":"user","content":"hello"}],"stream":true}`))
			result, err := svc.Forward(ctx, c, account, &ParsedRequest{Model: model, Stream: true, Body: body})
			if passthrough {
				require.ErrorIs(t, err, ErrUpstreamStreamErrorDelivered)
			} else {
				var committed *CommittedAnthropicStreamError
				require.ErrorAs(t, err, &committed)
			}
			var retry *UpstreamFailoverError
			require.NotErrorAs(t, err, &retry)
			require.True(t, result.HasFailedDeliveryReceipt())
			logs, billing := &openAIRecordUsageLogRepoStub{}, &openAIRecordUsageBillingRepoStub{}
			biller := newGatewayRecordUsageServiceWithBillingRepoForTest(logs, billing, nil, nil)
			gid := int64(2)
			in := &RecordUsageInput{Result: result, Account: account, User: &User{ID: 3},
				APIKey: &APIKey{ID: 4, GroupID: &gid, Group: &Group{ID: gid, RateMultiplier: 2}}}
			if subscription {
				in.Subscription = &UserSubscription{ID: 5}
				in.APIKey.Group.SubscriptionType = SubscriptionTypeSubscription
			}
			require.NoError(t, biller.RecordUsage(ctx, in))
			require.Equal(t, 40, logs.lastLog.OutputTokens)
			want := logs.lastLog.OutputCost * 2 * 3 / 40
			require.Positive(t, want)
			require.InDelta(t, want, logs.lastLog.ActualCost, 1e-12)
			if subscription {
				require.InDelta(t, want, billing.lastCmd.SubscriptionCost, 1e-12)
				require.Zero(t, billing.lastCmd.BalanceCost)
			} else {
				require.InDelta(t, want, billing.lastCmd.BalanceCost, 1e-12)
				require.Zero(t, billing.lastCmd.SubscriptionCost)
			}
			require.Equal(t, 1, billing.calls)
		}
	}
}
