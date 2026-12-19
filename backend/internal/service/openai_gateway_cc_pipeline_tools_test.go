//go:build unit

package service

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func ccToolFrame(calls string) string {
	return `data: {"choices":[{"delta":{"tool_calls":[` + calls + `]}}]}` + "\n\n"
}

func runCCToolStream(t *testing.T, endpoint string, body io.ReadCloser, interval int) (*httptest.ResponseRecorder, *OpenAIForwardResult, error) {
	t.Helper()
	defer body.Close()
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/"+endpoint, nil)
	resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: body}
	svc := &OpenAIGatewayService{cfg: ccIdleTimeoutTestConfig(interval)}
	const model = "gpt-5"
	var result *OpenAIForwardResult
	var err error
	if endpoint == "messages" {
		result, err = svc.streamChatCompletionsAsAnthropic(c, resp, forceChatMessagesFallbackAccount(), model, model, model, nil, nil, time.Now())
	} else {
		result, err = svc.streamChatCompletionsAsResponses(c, resp, forceChatResponsesFallbackAccount(), model, nil, nil, false, nil, model, model, nil, nil, time.Now())
	}
	return rec, result, err
}

func TestCCFallbackIndexlessTools(t *testing.T) {
	wire := ccToolFrame(`{"id":"a","function":{"name":"f","arguments":"{\"x\":"}},{"id":"b","function":{"name":"f","arguments":"{\"y\":"}}`) +
		ccToolFrame(`{"id":"a","function":{"arguments":"1}"}}`) +
		ccToolFrame(`{"id":"b","function":{"arguments":"2}"}}`) + "data: [DONE]\n\n"
	for _, endpoint := range []string{"messages", "responses"} {
		t.Run(endpoint, func(t *testing.T) {
			rec, r, err := runCCToolStream(t, endpoint, io.NopCloser(strings.NewReader(wire)), 0)
			require.NoError(t, err)
			require.False(t, r.HasFailedDeliveryReceipt())
			ids := map[int64]string{}
			args, done := map[string]string{}, map[string]string{}
			for _, line := range strings.Split(rec.Body.String(), "\n") {
				payload, ok := strings.CutPrefix(line, "data: ")
				if !ok || payload == "[DONE]" {
					continue
				}
				event := gjson.Parse(payload)
				idx := event.Get("index").Int()
				switch event.Get("type").String() {
				case "content_block_start":
					ids[idx] = event.Get("content_block.id").String()
				case "content_block_delta":
					args[ids[idx]] += event.Get("delta.partial_json").String()
				case "response.function_call_arguments.delta":
					args[event.Get("call_id").String()] += event.Get("delta").String()
				case "response.function_call_arguments.done":
					done[event.Get("call_id").String()] = event.Get("arguments").String()
				}
			}
			want := map[string]string{"a": `{"x":1}`, "b": `{"y":2}`}
			require.Equal(t, want, args)
			if endpoint == "responses" {
				require.Equal(t, want, done)
				require.Contains(t, rec.Body.String(), "event: response.completed")
			} else {
				require.Contains(t, rec.Body.String(), "event: message_stop")
			}
		})
	}
}

func TestCCFallbackToolFailures(t *testing.T) {
	const prefix = `data: {"choices":[{"delta":{"content":"hello world"}}],"usage":{"prompt_tokens":60,"completion_tokens":40}}` + "\n\n"
	const trailer = `data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}` + "\n\ndata: [DONE]\n\n"
	var tools []string
	for i := 0; i < 257; i++ {
		tools = append(tools, fmt.Sprintf(`{"id":"call_%d","function":{"name":"f"}}`, i))
	}
	overflow := ccToolFrame(strings.Join(tools, ","))
	two := ccToolFrame(`{"id":"a","function":{"name":"f"}},{"id":"b","function":{"name":"f"}}`)
	// The last frame alone fits. Retained tool metadata from the previous
	// frame must count against the same budget as text and reasoning.
	part := strings.Repeat("x", 4<<20)
	large := prefix + two + `data: {"choices":[{"delta":{"reasoning_content":"` + part + `","content":"` + part + `"}}]}` + "\n\n" + trailer
	for _, endpoint := range []string{"messages", "responses"} {
		for _, tc := range []struct {
			name, wire, cause string
			first, hanging    bool
		}{
			{"first frame overflow", overflow + trailer, "tool limit", true, false},
			{"overflow after output", prefix + overflow + trailer, "tool limit", false, false},
			{"overflow without EOF", prefix + overflow, "tool limit", false, true},
			{"cumulative bytes", large, "byte limit", false, false},
			{"ambiguous fragment", prefix + two + ccToolFrame(`{"function":{"arguments":"{}"}}`) + trailer, "ambiguous", false, false},
			{"incomplete JSON", prefix + two + ccToolFrame(`{"id":"b","function":{"arguments":"{"}}`) + trailer, "invalid JSON", false, false},
		} {
			t.Run(endpoint+"/"+tc.name, func(t *testing.T) {
				body := io.NopCloser(strings.NewReader(tc.wire))
				interval := 0
				if tc.hanging {
					body = newHangingUpstreamBody(t, tc.wire)
					interval = 1
				}
				rec, r, err := runCCToolStream(t, endpoint, body, interval)
				require.ErrorContains(t, err, tc.cause)
				require.NotNil(t, r)
				require.True(t, r.HasFailedDeliveryReceipt())
				out := rec.Body.String()
				for _, forbidden := range []string{"message_stop", "message_delta", "response.completed", "response.incomplete", "response.function_call_arguments.done", "[DONE]"} {
					require.False(t, strings.Contains(out, forbidden), "unexpected success marker %q", forbidden)
				}
				require.False(t, strings.Contains(out, "xxxxxxxx"), "rejected chunk leaked to client")
				if tc.first {
					require.Equal(t, http.StatusBadGateway, rec.Code)
					require.True(t, gjson.Get(out, "error").IsObject())
					require.Zero(t, r.failedDelivery.outputTokens)
					return
				}
				require.Equal(t, 60, r.Usage.InputTokens)
				require.Equal(t, 40, r.Usage.OutputTokens)
				require.Equal(t, 2, r.failedDelivery.outputTokens)
				failure := "event: error"
				if endpoint == "responses" {
					failure = "event: response.failed"
				}
				require.Equal(t, 1, strings.Count(out, failure))
			})
		}
	}
}
