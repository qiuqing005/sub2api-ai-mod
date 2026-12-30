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

func TestClaudeCachePrefixAudioSurvivesToolPairRepair(t *testing.T) {
	var req ChatCompletionsRequest
	require.NoError(t, json.Unmarshal([]byte(`{"model":"gemini-3.1-pro-high","messages":[
		{"role":"tool","tool_call_id":"missing","content":"orphan"},
		{"role":"developer","content":"transcribe"},
		{"role":"user","content":[
			{"type":"file","file":{"file_data":"data:audio/wav;base64,YXVkaW8="}},
			{"type":"input_audio","input_audio":{"format":"wav","data":"YXVkaW8="}}
		]}
	]}`), &req))
	converted, err := ChatCompletionsToResponsesForGemini(&req)
	require.NoError(t, err)
	prefix := &ClaudeCachePrefix{Chat: true, MidSystem: true}
	out, err := ResponsesToAnthropicRequestWithPrefix(converted, prefix)
	require.NoError(t, err)
	require.False(t, prefix.UsedSystem)
	require.Equal(t, "transcribe", gjson.GetBytes(out.System, "0.text").String())
	require.Len(t, out.Messages, 1)
	require.JSONEq(t, `["document","image"]`, gjson.GetBytes(out.Messages[0].Content, "#.type").Raw)
}

func TestClaudeCachePrefixChatSignedThinking(t *testing.T) {
	signed := encodeAnthropicThinking(AnthropicContentBlock{Type: "thinking", Thinking: "plan", Signature: "sig"})
	redacted := encodeAnthropicThinking(AnthropicContentBlock{Type: "redacted_thinking", Data: "hidden"})
	convert := func(t *testing.T, messages string) *AnthropicRequest {
		t.Helper()
		raw := []byte(`{"model":"claude-opus-5-5","messages":[{"role":"user","content":"start"},` + messages + `]}`)
		var req ChatCompletionsRequest
		require.NoError(t, json.Unmarshal(raw, &req))
		converted, err := ChatCompletionsToResponsesWithOptions(&req, ChatCompletionsToResponsesOptions{ReplayAnthropicThinking: true})
		require.NoError(t, err)
		prefix := &ClaudeCachePrefix{Source: raw, Chat: true, MidSystem: true}
		out, err := ResponsesToAnthropicRequestWithPrefix(converted, prefix)
		require.NoError(t, err)
		require.False(t, prefix.UsedSystem)
		return out
	}

	t.Run("consecutive instructions after thinking only", func(t *testing.T) {
		out := convert(t, `{"role":"assistant","content":null,"reasoning_details":[
			{"type":"reasoning.encrypted","format":"anthropic-claude-v1","data":"`+signed+`"}]},
			{"role":"system","content":[{"type":"text","text":"one","cache_control":{"type":"ephemeral","ttl":"1h"}}]},
			{"role":"system","content":"two"},
			{"role":"developer","content":"three"},
			{"role":"developer","content":"four","cache_control":{"type":"ephemeral","ttl":"5m"}},
			{"role":"user","content":"continue","cache_control":{"type":"ephemeral"}}`)
		require.JSONEq(t, `[
			{"type":"text","text":"one","cache_control":{"type":"ephemeral","ttl":"1h"}},
			{"type":"text","text":"two"},{"type":"text","text":"three"},
			{"type":"text","text":"four","cache_control":{"type":"ephemeral","ttl":"5m"}}
		]`, string(out.System))
		require.Len(t, out.Messages, 3)
		require.JSONEq(t, `[{"type":"thinking","thinking":"plan","signature":"sig"}]`, string(out.Messages[1].Content))
		require.JSONEq(t, `[{"type":"text","text":"continue","cache_control":{"type":"ephemeral"}}]`, string(out.Messages[2].Content))
	})

	t.Run("thinking only before another assistant", func(t *testing.T) {
		out := convert(t, `{"role":"assistant","content":null,"reasoning_details":[
			{"type":"reasoning.encrypted","format":"anthropic-claude-v1","data":"`+signed+`"}]},
			{"role":"assistant","content":"answer","cache_control":{"type":"ephemeral","ttl":"1h"}},
			{"role":"user","content":"next"}`)
		require.Len(t, out.Messages, 3)
		require.JSONEq(t, `[
			{"type":"thinking","thinking":"plan","signature":"sig"},
			{"type":"text","text":"answer","cache_control":{"type":"ephemeral","ttl":"1h"}}
		]`, string(out.Messages[1].Content))
	})

	t.Run("filtered details before text and tool call", func(t *testing.T) {
		out := convert(t, `{"role":"assistant","content":"checking","cache_control":{"type":"ephemeral","ttl":"1h"},
			"reasoning_details":[
				{"type":"reasoning.encrypted","format":"anthropic-claude-v1","data":"`+signed+`"},
				{"type":"reasoning.encrypted","format":"anthropic-claude-v1","data":"invalid"},
				{"type":"reasoning.encrypted","format":"anthropic-claude-v1","data":"`+redacted+`"}],
			"tool_calls":[{"id":"toolu_1","type":"function","function":{"name":"lookup","arguments":"{}"}}]},
			{"role":"tool","tool_call_id":"toolu_1","content":"found","cache_control":{"type":"ephemeral","ttl":"5m"}}`)
		require.Len(t, out.Messages, 3)
		require.JSONEq(t, `[
			{"type":"thinking","thinking":"plan","signature":"sig"},
			{"type":"redacted_thinking","data":"hidden"},
			{"type":"text","text":"checking","cache_control":{"type":"ephemeral","ttl":"1h"}},
			{"type":"tool_use","id":"toolu_1","name":"lookup","input":{}}
		]`, string(out.Messages[1].Content))
		require.JSONEq(t, `[{"type":"tool_result","tool_use_id":"toolu_1","content":"found","cache_control":{"type":"ephemeral","ttl":"5m"}}]`, string(out.Messages[2].Content))
	})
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
