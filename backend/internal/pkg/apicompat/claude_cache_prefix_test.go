package apicompat

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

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
