//go:build unit

package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestCCFallbackTerminal(t *testing.T) {
	const text = `data: {"id":"cc1","choices":[{"index":0,"delta":{"content":"hello world"},"finish_reason":null}]}` + "\n\n"
	const finish = `data: {"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}` + "\n\n"
	const usage = `data: {"choices":[],"usage":{"prompt_tokens":60,"completion_tokens":40}}` + "\n\n"
	const failure = `{"error":{"code":"server_error","message":"provider failed"},"usage":{"prompt_tokens":60,"completion_tokens":40}}`
	const done = "data: [DONE]\n\n"
	for _, path := range []string{"/v1/messages", "/v1/responses"} {
		for _, tc := range []struct {
			name, wire string
			json, ok   bool
		}{
			{"clean EOF", text, false, false},
			{"empty usage", text + `data: {"choices":[],"usage":{}}` + "\n\n", false, false},
			{"partial with running usage", `data: {"choices":[{"delta":{"content":"hello world"}}],"usage":{"prompt_tokens":60,"completion_tokens":40}}` + "\n\n", false, false},
			{"error before done", text + "data: " + failure + "\n\n" + done, false, false},
			{"error after finish", text + finish + "data: " + failure + "\n\n" + done, false, false},
			{"named error", text + "event: error\ndata: {\"message\":\"failed\"}\n\n" + done, false, false},
			{"bare error", text + failure + "\n\n" + done, false, false},
			{"first error", "data: " + failure + "\n\n" + done, false, false},
			{"choice error", text + `data: {"choices":[{"delta":{},"finish_reason":"error"}]}` + "\n\n" + done, false, false},
			{"malformed", text + "data: {\"choices\":\n\n" + done, false, false},
			{"hidden only", `data: {"choices":[{"delta":{"reasoning_content":"hidden"}}]}` + "\n\n" + usage + "data: " + failure + "\n\n", false, false},
			{"flush failure", text + strings.Replace(text, "hello world", "not-delivered", 1) + "data: " + failure + "\n\n", false, false},
			{"short write", text + "data: " + failure + "\n\n", false, false},
			{"JSON error", failure, true, false},
			{"JSON error with choices", `{"error":{"message":"bad"},"choices":[{"message":{"content":"incorrect"},"finish_reason":"stop"}]}`, true, false},
			{"finish without sentinel", text + finish, false, true},
			{"usage trailer", text + usage, false, true},
			{"sentinel only", done, false, true},
			{"null error", text + `data: {"choices":[{"delta":{},"finish_reason":"stop"}],"error":null}` + "\n\n" + usage + done, false, true},
		} {
			t.Run(path+"/"+tc.name, func(t *testing.T) {
				rec := httptest.NewRecorder()
				var writer http.ResponseWriter = rec
				if tc.name == "flush failure" {
					writer = failSecondTextFlush{rec}
				}
				c, _ := gin.CreateTestContext(writer)
				if tc.name == "short write" {
					c.Writer = shortCCTextWriter{c.Writer}
				}
				body := fmt.Sprintf(`{"model":"gpt-5","input":"hi","stream":%t}`, !tc.json)
				messages := path == "/v1/messages"
				if messages {
					body = fmt.Sprintf(`{"model":"gpt-5","messages":[{"role":"user","content":"hi"}],"max_tokens":64,"stream":%t}`, !tc.json)
				}
				c.Request = httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
				contentType := "text/event-stream"
				if tc.json {
					contentType = "application/json"
				}
				up := &httpUpstreamRecorder{resp: &http.Response{
					StatusCode: 200, Header: http.Header{"Content-Type": {contentType}},
					Body: io.NopCloser(strings.NewReader(tc.wire)),
				}}
				svc := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig(), httpUpstream: up}
				var r *OpenAIForwardResult
				var err error
				account := forceChatResponsesFallbackAccount()
				terminal, failureEvent := "event: response.completed", "event: response.failed"
				if messages {
					account = forceChatMessagesFallbackAccount()
					terminal, failureEvent = "event: message_stop", "event: error"
					r, err = svc.ForwardAsAnthropic(context.Background(), c, account, []byte(body), "", "")
				} else {
					r, err = svc.Forward(context.Background(), c, account, []byte(body))
				}
				require.Len(t, up.requests, 1)
				out := rec.Body.String()
				if tc.ok {
					require.NoError(t, err)
					require.Contains(t, out, terminal)
					require.False(t, r.HasFailedDeliveryReceipt())
					return
				}
				require.Error(t, err)
				var retry *UpstreamFailoverError
				require.False(t, errors.As(err, &retry))
				require.NotContains(t, out, terminal)
				require.NotContains(t, out, "data: [DONE]")
				if tc.json || tc.name == "first error" {
					require.Equal(t, 502, rec.Code)
					require.True(t, gjson.Get(out, "error").IsObject())
					if tc.name == "first error" {
						require.True(t, r.HasFailedDeliveryReceipt())
						require.Zero(t, r.failedDelivery.outputTokens)
					}
					return
				}
				require.True(t, IsResponseCommitted(c))
				require.True(t, r.HasFailedDeliveryReceipt())
				require.NotEmpty(t, r.RequestID)
				if tc.name == "short write" {
					require.True(t, r.ClientDisconnect)
					require.Zero(t, r.failedDelivery.outputTokens)
					return
				}
				if tc.name != "flush failure" {
					require.Equal(t, 1, strings.Count(out, failureEvent))
				}
				if tc.name == "hidden only" {
					require.Zero(t, r.failedDelivery.outputTokens)
					return
				}
				require.Contains(t, out, "hello world")
				require.Equal(t, 2, r.failedDelivery.outputTokens)
				if tc.name != "error before done" {
					return
				}
				require.Equal(t, 60, r.Usage.InputTokens)
				require.Equal(t, 40, r.Usage.OutputTokens)
				logs, ledger := &openAIRecordUsageLogRepoStub{}, &openAIRecordUsageBillingRepoStub{}
				billing := newOpenAIRecordUsageServiceWithBillingRepoForTest(logs, ledger, nil, nil, nil)
				in := &OpenAIRecordUsageInput{Result: r, Account: account, User: &User{ID: 5}, APIKey: &APIKey{ID: 11, Group: &Group{}}}
				require.NoError(t, billing.RecordUsage(context.Background(), in))
				require.Positive(t, logs.lastLog.OutputCost)
				require.InDelta(t, logs.lastLog.OutputCost*1.1*2/40, ledger.lastCmd.BalanceCost, 1e-12)
			})
		}
	}
}

type shortCCTextWriter struct{ gin.ResponseWriter }

func (w shortCCTextWriter) WriteString(frame string) (int, error) {
	if strings.Contains(frame, "hello world") {
		return w.ResponseWriter.WriteString(frame[:len(frame)/2])
	}
	return w.ResponseWriter.WriteString(frame)
}
