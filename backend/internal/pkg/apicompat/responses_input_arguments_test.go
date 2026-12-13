package apicompat

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestResponsesToAnthropicRequest_FunctionArgumentsReplay(t *testing.T) {
	for _, arguments := range []string{`"{\"value\":\"ok\"}"`, `{"value":"ok"}`} {
		t.Run(arguments, func(t *testing.T) {
			req := &ResponsesRequest{
				Model: "claude-opus-5-5",
				Input: json.RawMessage(fmt.Sprintf(`[
					{"role":"user","content":"Use the fixture tool."},
					{"type":"function_call","call_id":"call_fixture","name":"fixture","arguments":%s},
					{"type":"function_call_output","call_id":"call_fixture","output":"ok"},
					{"role":"user","content":"Continue from the tool result."}
				]`, arguments)),
			}
			converted, err := ResponsesToAnthropicRequest(req)
			require.NoError(t, err)
			found := false
			for _, message := range converted.Messages {
				if message.Role != "assistant" {
					continue
				}
				var blocks []AnthropicContentBlock
				require.NoError(t, json.Unmarshal(message.Content, &blocks))
				for _, block := range blocks {
					if block.Type == "tool_use" {
						require.Equal(t, "fixture", block.Name)
						require.JSONEq(t, `{"value":"ok"}`, string(block.Input))
						found = true
					}
				}
			}
			require.True(t, found, "tool call must survive conversation replay")
		})
	}
}

func TestResponsesInputItem_ArgumentsWireForms(t *testing.T) {
	const object = `{"id":9007199254740993,"nested":{"list":[true,null,"text"]},"decimal":1.2300}`
	encoded, err := json.Marshal(object)
	require.NoError(t, err)
	for _, tt := range []struct {
		name, field, want string
	}{
		{"string", `,"arguments":` + string(encoded), object},
		{"object", `,"arguments":` + object, object},
		{"empty_object", `,"arguments":{}`, `{}`},
		{"empty_string", `,"arguments":""`, ""},
		{"missing", "", ""},
		{"null", `,"arguments":null`, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var item ResponsesInputItem
			err := json.Unmarshal([]byte(`{"type":"function_call","name":"fixture"`+tt.field+`}`), &item)
			require.NoError(t, err)
			require.Equal(t, tt.want, item.Arguments, "do not round numbers or double-encode JSON")
		})
	}
}

func TestResponsesInputItem_ArgumentsRejectInvalidWireTypes(t *testing.T) {
	for _, arguments := range []string{`[]`, `[{}]`, `123`, `true`, `{"broken":}`} {
		t.Run(arguments, func(t *testing.T) {
			var item ResponsesInputItem
			err := json.Unmarshal([]byte(`{"type":"function_call","arguments":`+arguments+`}`), &item)
			require.Error(t, err, "invalid types must not be silently replaced with empty arguments")
		})
	}
}

func TestResponsesInputItem_ArgumentsPreserveOutputAndReset(t *testing.T) {
	var item ResponsesInputItem
	err := json.Unmarshal([]byte(`{"arguments":{"id":9007199254740993},"output":[{"type":"input_text","text":"result"}]}`), &item)
	require.NoError(t, err)
	require.Equal(t, `{"id":9007199254740993}`, item.Arguments)
	require.Equal(t, `[{"type":"input_text","text":"result"}]`, string(item.outputRaw))
	require.Equal(t, string(item.outputRaw), item.Output)
	err = json.Unmarshal([]byte(`{"arguments":"{}","output":"text"}`), &item)
	require.NoError(t, err)
	require.Equal(t, "{}", item.Arguments)
	require.Equal(t, "text", item.Output)
	require.Nil(t, item.outputRaw)
	err = json.Unmarshal([]byte(`{"role":"user","content":"next"}`), &item)
	require.NoError(t, err)
	require.Empty(t, item.Arguments)
	require.Empty(t, item.Output)
}

func TestResponsesToAnthropicRequest_ToolSearchObjectHistory(t *testing.T) {
	req := &ResponsesRequest{Model: "claude-opus-5-5", Input: json.RawMessage(`[
		{"role":"user","content":"Read the tool result."},
		{"type":"tool_search_call","call_id":null,"arguments":{"paths":["fixture"]}},
		{"role":"user","content":"Continue."}
	]`)}
	converted, err := ResponsesToAnthropicRequest(req)
	require.NoError(t, err, "structured history must not abort the entire conversation")
	require.NotEmpty(t, converted.Messages)
}

func TestResponsesToAnthropicRequest_AllowsToolSearchCallObjectArgumentsWithoutTools(t *testing.T) {
	// Compaction / follow-up requests often omit `tools`, so AdaptResponsesClientTools
	// does not lower historical tool_search_call items whose `arguments` is a JSON object.
	req := &ResponsesRequest{
		Model: "claude-opus-5-5",
		Input: json.RawMessage(`[
			{"type":"message","role":"user","content":[{"type":"input_text","text":"find git tools"}]},
			{"type":"tool_search_call","id":"tsc_1","call_id":"call_ts1","execution":"client","status":"completed","arguments":{"query":"git","limit":5}},
			{"type":"tool_search_output","id":"tso_1","call_id":"call_ts1","execution":"client","status":"completed","tools":[{"type":"function","name":"git_status","parameters":{"type":"object"}}]},
			{"type":"message","role":"user","content":[{"type":"input_text","text":"continue"}]}
		]`),
	}

	got, err := ResponsesToAnthropicRequest(req)
	require.NoError(t, err)
	require.NotEmpty(t, got.Messages)
	// Both user turns survive (merged into one user message because tool_search items are skipped).
	require.Len(t, got.Messages, 1)
	require.Equal(t, "user", got.Messages[0].Role)
	require.Contains(t, string(got.Messages[0].Content), "find git tools")
	require.Contains(t, string(got.Messages[0].Content), "continue")
}

func TestResponsesToAnthropicRequest_AllowsFunctionCallObjectArguments(t *testing.T) {
	req := &ResponsesRequest{
		Model: "claude-sonnet-5-5",
		Input: json.RawMessage(`[
			{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]},
			{"type":"function_call","call_id":"call_obj","name":"lookup","arguments":{"city":"Phoenix","limit":3}},
			{"type":"function_call_output","call_id":"call_obj","output":"sunny"}
		]`),
	}

	got, err := ResponsesToAnthropicRequest(req)
	require.NoError(t, err)
	require.Len(t, got.Messages, 3)

	var blocks []AnthropicContentBlock
	require.NoError(t, json.Unmarshal(got.Messages[1].Content, &blocks))
	require.Len(t, blocks, 1)
	require.Equal(t, "tool_use", blocks[0].Type)
	require.Equal(t, "lookup", blocks[0].Name)
	require.JSONEq(t, `{"city":"Phoenix","limit":3}`, string(blocks[0].Input))
}

func TestResponsesInputItem_UnmarshalArgumentsStringAndNull(t *testing.T) {
	var strItem ResponsesInputItem
	require.NoError(t, json.Unmarshal([]byte(`{"type":"function_call","call_id":"c1","name":"f","arguments":"{\"a\":1}"}`), &strItem))
	require.Equal(t, `{"a":1}`, strItem.Arguments)

	var objItem ResponsesInputItem
	require.NoError(t, json.Unmarshal([]byte(`{"type":"tool_search_call","call_id":"c2","arguments":{"query":"x"}}`), &objItem))
	require.JSONEq(t, `{"query":"x"}`, objItem.Arguments)

	var nullItem ResponsesInputItem
	require.NoError(t, json.Unmarshal([]byte(`{"type":"tool_search_call","call_id":"c3","arguments":null}`), &nullItem))
	require.Equal(t, "", nullItem.Arguments)
}
