package apicompat

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestClaude56CachePrefixAndToolHistory(t *testing.T) {
	for _, model := range []string{"claude-opus-5-6", "claude-sonnet-5-6"} {
		req := &ResponsesRequest{
			Model: model, Stream: true, Instructions: "root",
			Reasoning: &ResponsesReasoning{Effort: "xhigh"},
			Input: json.RawMessage(`[
				{"role":"user","content":"look"},
				{"type":"function_call","call_id":"call_A","name":"view","arguments":"{}"},
				{"type":"function_call_output","call_id":"call_A","output":[{"type":"input_image","image_url":"https://example.test/result.png"}]},
				{"role":"developer","content":"change"},
				{"role":"user","content":"continue"}
			]`),
		}
		prefix := &ClaudeCachePrefix{MidSystem: true}
		out, err := ResponsesToAnthropicRequestWithPrefix(req, prefix)
		require.NoError(t, err)
		require.True(t, prefix.UsedSystem)
		require.Equal(t, "adaptive", out.Thinking.Type)
		require.Equal(t, "xhigh", out.OutputConfig.Effort)
		require.Equal(t, 128000, out.MaxTokens)
		raw, err := json.Marshal(out.Messages)
		require.NoError(t, err)
		require.JSONEq(t, `["user","assistant","user","system","user"]`, gjson.GetBytes(raw, "#.role").Raw)
		require.NotEmpty(t, gjson.GetBytes(raw, "1.content.0.id").String())
		require.Equal(t, gjson.GetBytes(raw, "1.content.0.id").String(), gjson.GetBytes(raw, "2.content.0.tool_use_id").String())
		require.Equal(t, "https://example.test/result.png", gjson.GetBytes(raw, "2.content.0.content.0.source.url").String())
	}
}

func TestClaudeCachePrefixSystemOrder(t *testing.T) {
	for _, tc := range []struct {
		name, input, top, roles, mid string
	}{
		{
			"consecutive users",
			`[{"role":"system","content":"base"},{"role":"user","content":"a"},{"role":"developer","content":"change"},{"role":"user","content":"b"}]`,
			`["root","base"]`, `["user","system","user"]`, `["change"]`,
		},
		{
			"trailing assistant without a legal slot",
			`[{"role":"user","content":"a"},{"role":"developer","content":"earlier"},{"role":"assistant","content":"b"},{"role":"system","content":"last"}]`,
			`["root","earlier","last"]`, `["user","assistant"]`, "",
		},
		{
			"orphan result removed during pairing",
			`[{"type":"function_call_output","call_id":"missing","output":"x"},{"role":"system","content":"last"}]`,
			`["root","last"]`, `[]`, "",
		},
		{
			"parallel results stay adjacent",
			`[{"role":"user","content":"a"},{"type":"function_call","name":"a","call_id":"a"},{"type":"function_call","name":"b","call_id":"b"},
			{"type":"function_call_output","call_id":"a","output":"A"},{"role":"system","content":"one"},{"type":"function_call_output","call_id":"b","output":"B"},
			{"role":"developer","content":"two"},{"role":"assistant","content":"ok"}]`,
			`["root"]`, `["user","assistant","user","system","assistant"]`, `["one","two"]`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := &ResponsesRequest{Instructions: "root", Model: "claude-opus-5-5", Input: json.RawMessage(tc.input)}
			p := &ClaudeCachePrefix{MidSystem: true}
			out, err := ResponsesToAnthropicRequestWithPrefix(req, p)
			require.NoError(t, err)
			require.JSONEq(t, tc.top, gjson.GetBytes(out.System, "#.text").Raw)
			raw, err := json.Marshal(out.Messages)
			require.NoError(t, err)
			require.JSONEq(t, tc.roles, gjson.GetBytes(raw, "#.role").Raw)
			require.Equal(t, tc.mid != "", p.UsedSystem)
			if tc.mid != "" {
				require.JSONEq(t, tc.mid, gjson.GetBytes(raw, `#(role=="system").content.#.text`).Raw)
			}
		})
	}
}
