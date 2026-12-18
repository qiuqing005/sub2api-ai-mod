//go:build unit

package service

import (
	"encoding/json"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/antigravity"
	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestGeminiToolRefsAcrossChannels(t *testing.T) {
	const schema = `{"$defs":{"Node":{"type":"object","properties":{"name":{"type":"string","minLength":2},"children":{"type":"array","items":{"$ref":"#/$defs/Node"}}},"required":["name"]}},
		"allOf":[{"$ref":"#/$defs/Node"},{"properties":{"n":{"type":"integer","exclusiveMinimum":0}},"required":["n"]}],
		"properties":{"mode":{"oneOf":[{"const":"fast"},{"const":"safe"}]},"$ref":{"type":"boolean"}},
		"if":{"required":["n"]},"then":{"required":["mode"]}}`
	var root map[string]any
	require.NoError(t, json.Unmarshal([]byte(schema), &root))
	for _, custom := range []bool{false, true} {
		tool := map[string]any{"name": "f", "input_schema": root}
		if custom {
			tool = map[string]any{"name": "f", "type": "custom", "custom": tool}
		}
		tools, err := json.Marshal(convertClaudeToolsToGeminiTools([]any{tool}))
		require.NoError(t, err)
		params := gjson.GetBytes(tools, "0.functionDeclarations.0.parameters")
		require.Equal(t, "BOOLEAN", params.Get("properties.$ref.type").String())
		require.Equal(t, "STRING", params.Get("properties.children.items.type").String())
		require.Equal(t, "safe", params.Get("properties.mode.anyOf.1.enum.0").String())
		require.Equal(t, int64(1), params.Get("properties.n.minimum").Int())
		require.Contains(t, params.Get("properties.name.description").String(), "minLength")
		require.Contains(t, params.Get("description").String(), "then")
		require.ElementsMatch(t, []any{"n", "name"}, params.Get("required").Value())
	}
	for _, field := range []string{"parameters", "parametersJsonSchema", "parameters_json_schema"} {
		body, err := cleanGeminiRequest([]byte(`{"tools":[{"function_declarations":[{"name":"f","` + field + `":` + schema + `}]}]}`))
		require.NoError(t, err)
		params := gjson.GetBytes(body, "tools.0.function_declarations.0.parameters")
		require.Equal(t, "boolean", params.Get("properties.$ref.type").String())
		require.Equal(t, "string", params.Get("properties.children.items.type").String())
		require.Equal(t, "safe", params.Get("properties.mode.enum.1").String())
		require.Contains(t, params.Get("properties.name.description").String(), "minLen")
		require.Contains(t, params.Get("description").String(), "then")
		require.ElementsMatch(t, []any{"n", "name"}, params.Get("required").Value())
	}
	_ = antigravity.CleanJSONSchema(root)
	after, _ := json.Marshal(root)
	require.JSONEq(t, schema, string(after))
}

func TestGeminiToolRefsUnionKeepsAllFields(t *testing.T) {
	var root map[string]any
	require.NoError(t, json.Unmarshal([]byte(`{"oneOf":[
		{"properties":{"op":{"const":"read"},"path":{"type":"string"}},"required":["op","path"]},
		{"properties":{"op":{"const":"wait"},"ms":{"type":"number"}},"required":["op","ms"]}
	]}`), &root))
	got := antigravity.CleanJSONSchema(root)
	require.Equal(t, []any{"op"}, got["required"])
	props := got["properties"].(map[string]any)
	require.Contains(t, props, "ms")
	require.Contains(t, props, "path")
	require.Equal(t, []any{"read", "wait"}, props["op"].(map[string]any)["enum"])
}

func TestGeminiToolRefsBeforeAnthropicBridge(t *testing.T) {
	const schema = `{"$defs":{
		"Read":{"type":"object","properties":{"op":{"const":"read"},"path":{"type":"string"}},"required":["op","path"]},
		"Wait":{"type":"object","properties":{"op":{"const":"wait"},"ms":{"type":"integer"}},"required":["op","ms"]}},
		"oneOf":[{"$ref":"#/$defs/Read"},{"$ref":"#/$defs/Wait"}]}`
	for _, convert := range []func(*apicompat.ResponsesRequest) (*apicompat.AnthropicRequest, error){
		geminiResponsesToAnthropic, convertAntigravityCompatResponsesToAnthropic,
	} {
		req := &apicompat.ResponsesRequest{
			Model: "gemini", Input: json.RawMessage(`"hi"`),
			Tools: []apicompat.ResponsesTool{{Type: "function", Name: "act", Parameters: json.RawMessage(schema)}},
		}
		converted, err := convert(req)
		require.NoError(t, err)
		require.Equal(t, schema, string(req.Tools[0].Parameters))
		require.Len(t, converted.Tools, 1)
		got := gjson.ParseBytes(converted.Tools[0].InputSchema)
		require.Equal(t, "integer", got.Get("properties.ms.type").String())
		require.Equal(t, "string", got.Get("properties.path.type").String())
		require.Equal(t, []any{"op"}, got.Get("required").Value())
	}
}
