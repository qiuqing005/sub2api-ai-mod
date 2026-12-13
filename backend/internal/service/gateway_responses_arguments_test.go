//go:build unit

package service

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestForwardAsResponses_ArgumentsReplay(t *testing.T) {
	const arguments = `{"id":9007199254740993,"nested":{"enabled":true,"values":["ok",null]}}`
	for _, accountType := range []string{AccountTypeOAuth, AccountTypeAPIKey} {
		for _, stream := range []bool{true, false} {
			for _, shape := range []string{"string", "object", "namespace", "tool_search", "search_history"} {
				t.Run(fmt.Sprintf("%s/stream=%t/%s", accountType, stream, shape), func(t *testing.T) {
					account := &Account{ID: 502, Platform: PlatformAnthropic, Type: accountType, Concurrency: 1,
						Credentials: map[string]any{"access_token": "fixture-token", "api_key": "fixture-key"}}
					model := "claude-opus-5-5"
					if accountType == AccountTypeAPIKey {
						account.Credentials["model_mapping"] = map[string]any{"claude-5.5-opus": model}
						model = "claude-5.5-opus"
					}
					call := map[string]any{"type": "function_call", "call_id": "call_fixture", "name": "fixture", "arguments": json.RawMessage(arguments)}
					tool := map[string]any{"type": "function", "name": "fixture", "parameters": map[string]any{"type": "object"}}
					tools := []any{tool}
					input := []any{map[string]any{"role": "user", "content": "Read the fixture."}}
					wantName := "fixture"
					switch shape {
					case "string":
						call["arguments"] = arguments
					case "namespace":
						call["namespace"] = "testing"
						tools = []any{map[string]any{"type": "namespace", "name": "testing", "tools": []any{tool}}}
						wantName = "testing__fixture"
					case "tool_search":
						tools = append(tools, map[string]any{"type": "tool_search"})
						input = append(input,
							map[string]any{"type": "tool_search_call", "call_id": "call_search", "arguments": map[string]any{"query": "fixture"}},
							map[string]any{"type": "tool_search_output", "call_id": "call_search", "output": "fixture available"})
					case "search_history":
						input = append(input, map[string]any{"type": "tool_search_call", "call_id": nil, "arguments": map[string]any{"paths": []string{"fixture"}}})
					}
					input = append(input, call,
						map[string]any{"type": "function_call_output", "call_id": "call_fixture", "output": "fixture returned ok"},
						map[string]any{"role": "user", "content": "Continue from the result."})
					body, err := json.Marshal(map[string]any{"model": model, "stream": stream, "tools": tools, "input": input})
					require.NoError(t, err)
					rec := httptest.NewRecorder()
					c, _ := gin.CreateTestContext(rec)
					c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(string(body)))
					upstream := &outputBudgetAnthropicUpstream{}
					svc := &GatewayService{cfg: &config.Config{}, httpUpstream: upstream}
					result, err := svc.ForwardAsResponses(context.Background(), c, account, body, nil)
					require.NoError(t, err)
					require.NotNil(t, result)
					require.Equal(t, http.StatusOK, rec.Code)
					require.Contains(t, rec.Body.String(), `"status":"completed"`)
					require.Equal(t, "claude-opus-5-5", gjson.GetBytes(upstream.lastBody, "model").String())
					var callID string
					foundResult, foundSearch := false, false
					for _, msg := range gjson.GetBytes(upstream.lastBody, "messages").Array() {
						for _, block := range msg.Get("content").Array() {
							if block.Get("type").String() == "tool_use" && block.Get("name").String() == wantName {
								require.JSONEq(t, arguments, block.Get("input").Raw)
								require.Equal(t, "9007199254740993", block.Get("input.id").Raw)
								callID = block.Get("id").String()
							}
							if block.Get("type").String() == "tool_use" && block.Get("name").String() == "tool_search" {
								require.Equal(t, "fixture", block.Get("input.query").String())
								foundSearch = true
							}
							if block.Get("type").String() == "tool_result" && block.Get("tool_use_id").String() == callID && callID != "" {
								foundResult = true
							}
						}
					}
					require.NotEmpty(t, callID, "original arguments must reach the upstream tool call")
					require.True(t, foundResult, "matching tool output must survive replay")
					require.Equal(t, shape == "tool_search", foundSearch)
				})
			}
		}
	}
}
