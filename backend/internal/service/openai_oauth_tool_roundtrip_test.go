//go:build unit

package service

import (
	"bytes"
	"encoding/json"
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

func TestOAuthToolRoundTrip(t *testing.T) {
	for _, pass := range []bool{false, true} {
		t.Run(fmt.Sprintf("passthrough_%t", pass), func(t *testing.T) {
			checkOAuthToolRoundTrip(t, pass)
		})
	}
}

func BenchmarkOAuthToolRoundTrip(b *testing.B) {
	for _, pass := range []bool{false, true} {
		b.Run(fmt.Sprintf("passthrough_%t", pass), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				checkOAuthToolRoundTrip(b, pass)
			}
		})
	}
}

func checkOAuthToolRoundTrip(t testing.TB, pass bool) {
	t.Helper()
	const tool = "python"
	const callID = "call_local_42"
	const itemID = "fc_local_42"
	const arguments = `{"key":"alpha"}`
	const resultText = `{"value":17}`
	const message = `{"role":"user","content":"look up alpha"}`
	header := `{"model":"gpt-5.4","instructions":"Look up a value.","stream":true,"store":false,"tools":[{"type":"function","name":"python","parameters":{"type":"object","properties":{"key":{"type":"string"}}}}],"input":[`
	item := `{"type":"function_call","name":"lookup","id":"fc_local_42","call_id":"call_local_42","arguments":"{\"key\":\"alpha\"}"}`
	first := []string{
		`{"type":"response.output_item.added","output_index":0,"item":{"type":"function_call","name":"lookup","id":"fc_local_42","call_id":"call_local_42","arguments":""}}`,
		`{"type":"response.function_call_arguments.delta","item_id":"fc_local_42","output_index":0,"delta":"{\"key\":"}`,
		`{"type":"response.function_call_arguments.delta","item_id":"fc_local_42","output_index":0,"delta":"\"alpha\"}"}`,
		`{"type":"response.function_call_arguments.done","item_id":"fc_local_42","output_index":0,"arguments":"{\"key\":\"alpha\"}"}`,
		`{"type":"response.output_item.done","output_index":0,"item":` + item + `}`,
		`{"type":"response.completed","response":{"id":"resp_one","created_at":7,"output":[` + item + `],"usage":{"input_tokens":9,"output_tokens":4}}}`,
	}
	second := []string{
		`{"type":"response.output_text.delta","delta":"17"}`,
		`{"type":"response.completed","response":{"id":"resp_two","created_at":8,"output":[{"type":"message","content":[{"type":"output_text","text":"17"}]}],"usage":{"input_tokens":14,"output_tokens":1}}}`,
	}
	response := func(events []string) *http.Response {
		wire := "data: " + strings.Join(events, "\n\ndata: ") + "\n\n"
		wire = strings.ReplaceAll(wire, `"name":"lookup"`, `"name":"python_tool"`)
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(wire))}
	}
	up := &httpUpstreamRecorder{responses: []*http.Response{response(first), response(second)}}
	s := newOpenAIImageGenerationControlTestService(up)
	account := &Account{ID: 17, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Concurrency: 5,
		Credentials: map[string]any{"access_token": "fixture"}, Extra: map[string]any{"openai_passthrough": pass}}
	forward := func(body string) (string, *OpenAIForwardResult) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(body))
		c.Request.Header.Set("User-Agent", "codex_cli_rs/0.144.1")
		r, err := s.Forward(c.Request.Context(), c, account, []byte(body))
		require.NoError(t, err)
		require.Equal(t, 200, rec.Code)
		require.Equal(t, "chatgpt.com", up.lastReq.URL.Host)
		return rec.Body.String(), r
	}
	wire, r := forward(header + message + `]}`)
	require.Equal(t, 9, r.Usage.InputTokens)
	require.Equal(t, 4, r.Usage.OutputTokens)
	require.Equal(t, codexPythonToolAlias, gjson.GetBytes(up.lastBody, `tools.#(name=="python_tool").name`).String())
	var params strings.Builder
	var finalItem gjson.Result
	var events []string
	forEachOpenAISSEFrame(wire, func(_ string, data []byte) {
		root := gjson.ParseBytes(data)
		kind := root.Get("type").String()
		events = append(events, kind)
		switch kind {
		case "response.output_item.added":
			require.Equal(t, callID, root.Get("item.call_id").String())
			require.Equal(t, tool, root.Get("item.name").String())
		case "response.function_call_arguments.delta":
			require.Equal(t, itemID, root.Get("item_id").String())
			params.WriteString(root.Get("delta").String())
		case "response.function_call_arguments.done":
			require.Equal(t, arguments, root.Get("arguments").String())
		case "response.output_item.done":
			finalItem = root.Get("item")
		}
	})
	require.Equal(t, []string{"response.output_item.added", "response.function_call_arguments.delta", "response.function_call_arguments.delta", "response.function_call_arguments.done", "response.output_item.done", "response.completed"}, events)
	require.Equal(t, arguments, params.String())
	require.JSONEq(t, strings.Replace(item, `"name":"lookup"`, `"name":"python"`, 1), finalItem.Raw)
	output, err := json.Marshal(map[string]string{"type": "function_call_output", "call_id": finalItem.Get("call_id").String(), "output": resultText})
	require.NoError(t, err)
	wire, r = forward(header + message + "," + finalItem.Raw + "," + string(output) + `]}`)
	require.Len(t, up.requests, 2)
	sent := gjson.GetBytes(up.lastBody, "input")
	call := sent.Get(`#(type=="function_call")`)
	result := sent.Get(`#(type=="function_call_output")`)
	wantID := callID
	if !pass {
		wantID = normalizeCodexCallID(callID)
	}
	require.Equal(t, wantID, call.Get("call_id").String())
	require.Equal(t, wantID, result.Get("call_id").String())
	require.Equal(t, arguments, call.Get("arguments").String())
	require.Equal(t, resultText, result.Get("output").String())
	require.Equal(t, codexPythonToolAlias, call.Get("name").String())
	require.Contains(t, wire, `"delta":"17"`)
	require.Equal(t, 14, r.Usage.InputTokens)
	require.Equal(t, 1, r.Usage.OutputTokens)
}

func TestOAuthToolNameFastPathCompatibility(t *testing.T) {
	reverse := map[string]string{"python_tool": "python"}
	for _, tc := range []struct{ data, path string }{
		{`{"type":"response.output_item.done","item":{"type":"function_call","na\u006de":"python_tool"}}`, "item.name"},
		{`{"choices":[{"delta":{"tool_calls":[{"function":{"name":"pytho\u006e_tool"}}]}}]}`, "choices.0.delta.tool_calls.0.function.name"},
		{`{"type":"content_block_start","content_block":{"type":"tool_use","nam\u0065":"python_tool"}}`, "content_block.name"},
	} {
		got := restoreCodexToolNamesInJSON([]byte(tc.data), reverse)
		require.Equal(t, "python", gjson.GetBytes(got, tc.path).String())
	}
	for _, wire := range []string{
		`{"type":"response.function_call_arguments.delta","delta":"{\"name\":\"python_tool\"}"}`,
		`{"type":"response.output_item.done","item":{"type":"function_call","name":"python_tool"}} {}`,
		`{"type":"response.output_item.done","item":{"type":"function_call","name":"python_tool"}}!`,
	} {
		require.Equal(t, wire, string(restoreCodexToolNamesInJSON([]byte(wire), reverse)))
	}
}

func BenchmarkOAuthToolEventRestore(b *testing.B) {
	reverse := map[string]string{"python_tool": "python"}
	for _, tc := range []struct{ name, data string }{
		{"arguments_64", `{"type":"response.function_call_arguments.delta","delta":"` + strings.Repeat("x", 64) + `"}`},
		{"arguments_4096", `{"type":"response.function_call_arguments.delta","delta":"` + strings.Repeat("x", 4096) + `"}`},
		{"item_with_name", `{"type":"response.output_item.done","item":{"type":"function_call","name":"python_tool","call_id":"call_A"}}`},
	} {
		b.Run(tc.name, func(b *testing.B) {
			wire := []byte(tc.data)
			b.ReportAllocs()
			for b.Loop() {
				got := restoreCodexToolNamesInJSON(wire, reverse)
				if tc.name == "item_with_name" {
					if bytes.Equal(got, wire) {
						b.Fatal("name not restored")
					}
				} else if !bytes.Equal(got, wire) {
					b.Fatal("arguments changed")
				}
			}
		})
	}
}
