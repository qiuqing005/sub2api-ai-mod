package toolschema

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestExpandLocalRefsPointersAndSiblings(t *testing.T) {
	var root map[string]any
	require.NoError(t, json.Unmarshal([]byte(`{
		"$defs":{"a/b~ c":{"oneOf":[{"type":"integer"}]},"B":{"type":"object","properties":{"x":{"type":"number","minimum":3}},"required":["x"]}},
		"definitions":{"B":{"type":"boolean"}},
		"properties":{
			"escaped":{"$ref":"#/$defs/a~1b~0%20c/oneOf/0"},
			"copy":{"$ref":"#/$defs/B","properties":{"x":{"description":"local"},"y":{"type":"string"}},"required":["y","x"]},
			"original":{"$ref":"#/$defs/B"},
			"$ref":{"$ref":"#/definitions/B"},
			"literal":{"default":{"$ref":"#/definitions/B"}},
			"external":{"$ref":"https://invalid.example/#/definitions/B","description":"keep"},
			"missing":{"$ref":"#/wrong/B","type":"array","items":{"type":"string"}}
		}}`), &root))
	before, _ := json.Marshal(root)
	out := ExpandLocalRefs(root)
	props := out["properties"].(map[string]any)
	require.Equal(t, "integer", props["escaped"].(map[string]any)["type"])
	require.Equal(t, "boolean", props["$ref"].(map[string]any)["type"])
	require.Equal(t, map[string]any{"$ref": "#/definitions/B"}, props["literal"].(map[string]any)["default"])
	require.Equal(t, map[string]any{"type": "string", "description": "keep"}, props["external"])
	require.Equal(t, "array", props["missing"].(map[string]any)["type"])
	copy := props["copy"].(map[string]any)
	require.ElementsMatch(t, []any{"x", "y"}, copy["required"])
	x := copy["properties"].(map[string]any)["x"].(map[string]any)
	require.Equal(t, map[string]any{"type": "number", "minimum": float64(3), "description": "local"}, x)
	x["minimum"] = 10
	original := props["original"].(map[string]any)["properties"].(map[string]any)
	require.Equal(t, map[string]any{"type": "number", "minimum": float64(3)}, original["x"])
	after, _ := json.Marshal(root)
	require.Equal(t, before, after)
}

func TestExpandLocalRefsCyclesAndBudget(t *testing.T) {
	ref := func(name string) map[string]any { return map[string]any{"$ref": "#/$defs/" + name} }
	defs := map[string]any{
		"A": ref("B"), "B": ref("A"), "C": ref("C"),
		"large": map[string]any{"type": "number", "description": strings.Repeat("x", maxBytes+1)},
	}
	for i := range 35 {
		next := ref(fmt.Sprint(i + 1))
		defs[fmt.Sprint(i)] = map[string]any{"properties": map[string]any{"left": next, "right": next}}
	}
	for _, target := range []string{"A", "C", "large", "0"} {
		root := map[string]any{"$defs": defs, "properties": map[string]any{
			"branch": ref(target), "root": map[string]any{"$ref": "#"}, "z": map[string]any{"type": "integer"},
		}}
		got := ExpandLocalRefs(root)
		b, err := json.Marshal(got)
		require.NoError(t, err)
		require.Less(t, len(b), 100000)
		require.NotContains(t, string(b), "$ref")
		require.Contains(t, string(b), `"z":{"type":"integer"}`)
		require.Equal(t, got, ExpandLocalRefs(root))
	}
}
