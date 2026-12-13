//go:build unit

package service

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/openai_compat"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// Exercise both outbound protocols with tool history and streamed tool arguments.
// A stale mapping deliberately targets a different model to catch accidental reuse.
func TestForwardAsAnthropic_DisabledDispatchMappingToolRoundTrip(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, chat := range []bool{false, true} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("chat=%v/stream=%v", chat, stream), func(t *testing.T) {
				group := &Group{Platform: PlatformOpenAI, AllowMessagesDispatch: true,
					MessagesDispatchModelConfig: OpenAIMessagesDispatchModelConfig{
						DisableModelMapping: true,
						ExactModelMappings:  map[string]string{"gpt-6-luna": "gpt-6.1-sol"},
					}}
				body := []byte(fmt.Sprintf(`{"model":"gpt-6-luna","max_tokens":128,"stream":%v,
					"tools":[{"name":"mcp__probe__lookup","description":"Lookup fixture data","input_schema":{"type":"object","properties":{"key":{"type":"string"}},"required":["key"]}}],
					"tool_choice":{"type":"tool","name":"mcp__probe__lookup"},
					"messages":[{"role":"user","content":"Read alpha, then beta."},
					{"role":"assistant","content":[{"type":"tool_use","id":"call_previous","name":"mcp__probe__lookup","input":{"key":"alpha"}}]},
					{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_previous","content":"alpha-value"}]}]}`, stream))
				account := rawChatCompletionsTestAccount()
				account.Extra = map[string]any{
					openai_compat.ExtraKeyResponsesMode:      string(openai_compat.ResponsesSupportModeAuto),
					openai_compat.ExtraKeyResponsesSupported: true,
				}
				responseBody := "data: " + `{"type":"response.created","response":{"id":"resp_probe","model":"gpt-6-luna"}}` + "\n\n" +
					"data: " + `{"type":"response.output_item.added","output_index":0,"item":{"type":"function_call","id":"fc_probe","call_id":"call_probe","name":"mcp__probe__lookup","arguments":""}}` + "\n\n" +
					"data: " + `{"type":"response.function_call_arguments.delta","output_index":0,"item_id":"fc_probe","delta":"{\"key\":"}` + "\n\n" +
					"data: " + `{"type":"response.function_call_arguments.delta","output_index":0,"item_id":"fc_probe","delta":"\"beta\"}"}` + "\n\n" +
					"data: " + `{"type":"response.output_item.done","output_index":0,"item":{"type":"function_call","id":"fc_probe","call_id":"call_probe","name":"mcp__probe__lookup","arguments":"{\"key\":\"beta\"}"}}` + "\n\n" +
					"data: " + `{"type":"response.completed","response":{"id":"resp_probe","model":"gpt-6-luna","status":"completed","output":[{"type":"function_call","id":"fc_probe","call_id":"call_probe","name":"mcp__probe__lookup","arguments":"{\"key\":\"beta\"}"}],"usage":{"input_tokens":8,"output_tokens":6}}}` + "\n\n"
				contentType := "text/event-stream"
				if chat {
					account = forceChatMessagesFallbackAccount()
					if stream {
						responseBody = "data: " + `{"id":"chat_probe","model":"gpt-6-luna","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_probe","type":"function","function":{"name":"mcp__probe__lookup","arguments":"{\"key\":"}}]},"finish_reason":null}]}` + "\n\n" +
							"data: " + `{"id":"chat_probe","model":"gpt-6-luna","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"beta\"}"}}]},"finish_reason":"tool_calls"}]}` + "\n\n" +
							"data: " + `{"id":"chat_probe","choices":[],"usage":{"prompt_tokens":8,"completion_tokens":6}}` + "\n\ndata: [DONE]\n\n"
					} else {
						contentType = "application/json"
						responseBody = `{"id":"chat_probe","model":"gpt-6-luna","choices":[{"index":0,"message":{"role":"assistant","tool_calls":[{"id":"call_probe","type":"function","function":{"name":"mcp__probe__lookup","arguments":"{\"key\":\"beta\"}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":8,"completion_tokens":6}}`
					}
				}
				upstream := &httpUpstreamRecorder{resp: &http.Response{StatusCode: http.StatusOK,
					Header: http.Header{"Content-Type": []string{contentType}},
					Body:   io.NopCloser(strings.NewReader(responseBody)),
				}}
				svc := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig(), httpUpstream: upstream}
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(body))
				result, err := svc.ForwardAsAnthropic(context.Background(), c, account, body, "", group.ResolveMessagesDispatchModel("gpt-6-luna"))
				require.NoError(t, err)
				require.NotNil(t, result)
				require.Equal(t, http.StatusOK, rec.Code)
				require.Equal(t, "gpt-6-luna", gjson.GetBytes(upstream.lastBody, "model").String())
				require.Equal(t, "gpt-6-luna", result.Model)
				if chat {
					require.Equal(t, "/v1/chat/completions", upstream.lastReq.URL.Path)
					require.Equal(t, "mcp__probe__lookup", gjson.GetBytes(upstream.lastBody, "tools.0.function.name").String())
					require.Equal(t, "string", gjson.GetBytes(upstream.lastBody, "tools.0.function.parameters.properties.key.type").String())
					require.Equal(t, "mcp__probe__lookup", gjson.GetBytes(upstream.lastBody, "tool_choice.function.name").String())
					require.Equal(t, "call_previous", gjson.GetBytes(upstream.lastBody, `messages.#(role=="tool").tool_call_id`).String())
					require.Equal(t, "alpha-value", gjson.GetBytes(upstream.lastBody, `messages.#(role=="tool").content`).String())
				} else {
					require.Equal(t, "/v1/responses", upstream.lastReq.URL.Path)
					require.Equal(t, "mcp__probe__lookup", gjson.GetBytes(upstream.lastBody, "tools.0.name").String())
					require.Equal(t, "string", gjson.GetBytes(upstream.lastBody, "tools.0.parameters.properties.key.type").String())
					require.Equal(t, "mcp__probe__lookup", gjson.GetBytes(upstream.lastBody, "tool_choice.name").String())
					require.Equal(t, "call_previous", gjson.GetBytes(upstream.lastBody, `input.#(type=="function_call_output").call_id`).String())
					require.Equal(t, "alpha-value", gjson.GetBytes(upstream.lastBody, `input.#(type=="function_call_output").output`).String())
				}
				if stream {
					require.Contains(t, rec.Body.String(), "event: message_stop")
					require.Contains(t, rec.Body.String(), `"stop_reason":"tool_use"`)
					var partial string
					for _, line := range strings.Split(rec.Body.String(), "\n") {
						if strings.HasPrefix(line, "data: ") {
							data := strings.TrimPrefix(line, "data: ")
							if gjson.Get(data, "content_block.type").String() == "tool_use" {
								require.Equal(t, "mcp__probe__lookup", gjson.Get(data, "content_block.name").String())
							}
							partial += gjson.Get(data, "delta.partial_json").String()
						}
					}
					require.JSONEq(t, `{"key":"beta"}`, partial)
				} else {
					require.Equal(t, "gpt-6-luna", gjson.Get(rec.Body.String(), "model").String())
					require.Equal(t, "tool_use", gjson.Get(rec.Body.String(), "stop_reason").String())
					require.Equal(t, "mcp__probe__lookup", gjson.Get(rec.Body.String(), "content.0.name").String())
					require.JSONEq(t, `{"key":"beta"}`, gjson.Get(rec.Body.String(), "content.0.input").Raw)
				}
			})
		}
	}
}
