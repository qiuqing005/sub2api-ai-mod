//go:build unit

package service

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

const compactSearchFixture = `{"model":"gpt-6-luna","stream":true,"store":false,"instructions":"fixture","input":[{"type":"compaction_trigger"},{"type":"web_search_call","id":"ws_fixture","status":"completed","action":{"type":"search","query":"reference","queries":["reference"],"sources":[{"type":"url","url":"https://example.com/reference?a=1&b=2","title":"source","sequence":9007199254740993}]}},{"type":"message","role":"assistant","content":[{"type":"output_text","text":"The answer cites the reference."}]}]}`

// Ordinary turn shape: Codex local compaction or a model switch replays search
// history in a regular request. A bridged Claude search carries no ID/sources.
const turnSearchFixture = `{"model":"gpt-6-luna","stream":true,"store":false,"instructions":"fixture","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"find it"}]},{"type":"web_search_call","id":"ws_fixture","status":"completed","action":{"type":"search","query":"reference","queries":["reference"],"sources":[{"type":"url","url":"https://example.com/reference?a=1&b=2","title":"source","sequence":9007199254740993}]}},{"type":"web_search_call","status":"completed","action":{"type":"search","query":"bridged"}},{"type":"message","role":"assistant","content":[{"type":"output_text","text":"The answer cites the reference."}]},{"type":"message","role":"user","content":[{"type":"input_text","text":"summarize"}]}]}`

func compactSearchAccount() *Account {
	return &Account{Platform: PlatformOpenAI, Type: AccountTypeOAuth}
}

func requireCompactSearchContract(t *testing.T, body []byte, lite bool) {
	t.Helper()
	tools := gjson.GetBytes(body, "tools")
	if lite {
		tools = gjson.GetBytes(body, `input.#(type=="additional_tools").tools`)
	}
	search := tools.Get(`#(type=="web_search")`)
	require.True(t, search.Exists(), "hosted search replay without its declaration triggers response protection is unavailable")
	require.Equal(t, gjson.False, search.Get("external_web_access").Type)
	require.Equal(t, "none", gjson.GetBytes(body, "tool_choice").String())
	got := gjson.GetBytes(body, `input.#(type=="web_search_call").action`)
	want := gjson.Get(compactSearchFixture, `input.#(type=="web_search_call").action`)
	require.JSONEq(t, want.Raw, got.Raw)
	require.Equal(t, "9007199254740993", got.Get("sources.0.sequence").Raw)
}

func TestOAuthLiteSearchPreservesRawInputAndTrigger(t *testing.T) {
	const source = `{"type":"web_search_call","action":{"query":"a\u0026b","sequence":9007199254740993}}`
	body := []byte(" \n " + `{"meta":{"input":[]},"inp\u0075t":[ ` + source + ` , {"type":"compaction_trigger"} ],"tail":1.50e+34}`)
	next, changed, err := ensureOpenAIOAuthWebSearchToolForHistoryBody(body, true)
	require.NoError(t, err)
	require.True(t, changed)
	require.True(t, json.Valid(next))
	root := parseRawJSONView(next)
	require.Equal(t, `[]`, root.Get("meta.input").Raw)
	require.Equal(t, source, root.Get("input.0").Raw)
	require.Equal(t, "additional_tools", root.Get("input.1.type").String())
	require.Equal(t, "compaction_trigger", root.Get("input.2.type").String())
	require.Equal(t, "1.50e+34", root.Get("tail").Raw)
	require.Equal(t, "none", root.Get("tool_choice").String())
}

func TestCompactWebSearchHistoryPreservesNativeData(t *testing.T) {
	for _, lite := range []bool{false, true} {
		for _, rawTools := range []string{"", `null`, `[]`} {
			t.Run(fmt.Sprintf("lite=%t/tools=%s", lite, rawTools), func(t *testing.T) {
				body := []byte(compactSearchFixture)
				var err error
				if rawTools != "" {
					body, err = sjson.SetRawBytes(body, "tools", []byte(rawTools))
					require.NoError(t, err)
				}
				next, changed, err := normalizeOpenAIOAuthWebSearchHistory(body, compactSearchAccount(), lite)
				require.NoError(t, err)
				require.True(t, changed)
				requireCompactSearchContract(t, next, lite)
				again, changed, err := normalizeOpenAIOAuthWebSearchHistory(next, compactSearchAccount(), lite)
				require.NoError(t, err)
				require.False(t, changed)
				require.Equal(t, next, again)
			})
		}
	}
}

func requireTurnSearchContract(t *testing.T, original, body []byte, lite bool) {
	t.Helper()
	items := gjson.GetBytes(body, "input").Array()
	originalItems := gjson.GetBytes(original, "input").Array()
	tools := gjson.GetBytes(body, "tools")
	if lite {
		require.Len(t, items, len(originalItems)+1)
		last := items[len(items)-1]
		require.Equal(t, "additional_tools", last.Get("type").String())
		require.Equal(t, "developer", last.Get("role").String())
		tools = last.Get("tools")
		items = items[:len(items)-1]
	} else {
		require.Len(t, items, len(originalItems))
	}
	search := tools.Get(`#(type=="web_search")`)
	require.True(t, search.Exists(), "ordinary turns replaying web_search_call also need the declaration")
	require.Equal(t, gjson.False, search.Get("external_web_access").Type)
	for i := range originalItems {
		require.JSONEq(t, originalItems[i].Raw, items[i].Raw)
	}
	require.Equal(t, "9007199254740993", gjson.GetBytes(body, `input.#(type=="web_search_call").action.sources.0.sequence`).Raw)
}

func TestOAuthWebSearchHistoryRepairsOrdinaryTurns(t *testing.T) {
	for _, lite := range []bool{false, true} {
		for _, rawTools := range []string{"", `null`, `[]`} {
			t.Run(fmt.Sprintf("lite=%t/tools=%s", lite, rawTools), func(t *testing.T) {
				body := []byte(turnSearchFixture)
				var err error
				if rawTools != "" {
					body, err = sjson.SetRawBytes(body, "tools", []byte(rawTools))
					require.NoError(t, err)
				}
				body, err = sjson.SetBytes(body, "tool_choice", "auto")
				require.NoError(t, err)
				next, changed, err := normalizeOpenAIOAuthWebSearchHistory(body, compactSearchAccount(), lite)
				require.NoError(t, err)
				require.True(t, changed)
				requireTurnSearchContract(t, body, next, lite)
				require.Equal(t, "none", gjson.GetBytes(next, "tool_choice").String(), "a tool-less turn must not gain a callable search")
				again, changed, err := normalizeOpenAIOAuthWebSearchHistory(next, compactSearchAccount(), lite)
				require.NoError(t, err)
				require.False(t, changed)
				require.Equal(t, next, again)
			})
		}
	}
}

func TestOAuthWebSearchHistoryTurnWithFunctionToolsKeepsChoice(t *testing.T) {
	body, err := sjson.SetRawBytes([]byte(turnSearchFixture), "tools", []byte(`[{"type":"function","name":"echo","parameters":{"type":"object"}}]`))
	require.NoError(t, err)
	body, err = sjson.SetBytes(body, "tool_choice", "auto")
	require.NoError(t, err)
	next, changed, err := normalizeOpenAIOAuthWebSearchHistory(body, compactSearchAccount(), false)
	require.NoError(t, err)
	require.True(t, changed)
	require.Equal(t, "echo", gjson.GetBytes(next, "tools.0.name").String())
	require.Equal(t, "web_search", gjson.GetBytes(next, "tools.1.type").String())
	require.Equal(t, "auto", gjson.GetBytes(next, "tool_choice").String())
	requireTurnSearchContract(t, body, next, false)
}

func TestCompactWebSearchHistoryKeepsCallerToolsAndChoices(t *testing.T) {
	for _, lite := range []bool{false, true} {
		body, err := sjson.SetRawBytes([]byte(compactSearchFixture), "tools", []byte(`[{"type":"function","name":"lookup","parameters":{"type":"object"}}]`))
		require.NoError(t, err)
		body, err = sjson.SetRawBytes(body, "tool_choice", []byte(`{"type":"function","name":"lookup"}`))
		require.NoError(t, err)
		next, changed, err := normalizeOpenAIOAuthWebSearchHistory(body, compactSearchAccount(), lite)
		require.NoError(t, err)
		require.True(t, changed)
		require.Equal(t, "lookup", gjson.GetBytes(next, "tools.0.name").String())
		require.Equal(t, gjson.GetBytes(body, "tool_choice").Raw, gjson.GetBytes(next, "tool_choice").Raw)
	}
	for _, choice := range []string{`null`, `"auto"`, `"none"`, `"required"`, `{"type":"web_search"}`} {
		body, err := sjson.SetRawBytes([]byte(compactSearchFixture), "tool_choice", []byte(choice))
		require.NoError(t, err)
		next, _, err := normalizeOpenAIOAuthWebSearchHistory(body, compactSearchAccount(), false)
		require.NoError(t, err)
		if choice == `"required"` || strings.HasPrefix(choice, "{") {
			require.Equal(t, choice, gjson.GetBytes(next, "tool_choice").Raw)
		} else {
			require.Equal(t, "none", gjson.GetBytes(next, "tool_choice").String())
		}
	}
}

func TestOAuthWebSearchHistorySkipsUnrelatedAndDeclaredRequests(t *testing.T) {
	var err error
	for _, test := range []struct {
		body    []byte
		account *Account
	}{
		{[]byte(`{"input":[{"type":"message","role":"user","content":"web_search_call is just text here"}]}`), compactSearchAccount()},
		{[]byte(`{"input":[{"type":"message","role":"user","content":"x"}],"metadata":{"note":"web_search_call"}}`), compactSearchAccount()},
		{[]byte(`{"input":{"type":"web_search_call"}}`), compactSearchAccount()},
		{[]byte(compactSearchFixture), &Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey}},
		{[]byte(turnSearchFixture), &Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey}},
		{[]byte(compactSearchFixture), &Account{Platform: PlatformAnthropic, Type: AccountTypeOAuth}},
		{[]byte(compactSearchFixture), nil},
		{[]byte(`{"input":[{"type":"compaction_trigger"}]}`), compactSearchAccount()},
	} {
		next, changed, err := normalizeOpenAIOAuthWebSearchHistory(test.body, test.account, true)
		require.NoError(t, err)
		require.False(t, changed)
		require.Equal(t, test.body, next)
	}
	for _, typ := range []string{"web_search", "web_search_preview"} {
		for _, additional := range []bool{false, true} {
			path := "tools"
			body := []byte(compactSearchFixture)
			if additional {
				body, err = sjson.SetRawBytes(body, "input.-1", []byte(`{"type":"additional_tools","role":"developer"}`))
				require.NoError(t, err)
				path = "input.3.tools"
			}
			body, err = sjson.SetRawBytes(body, path, []byte(`[{"type":"`+typ+`","external_web_access":true}]`))
			require.NoError(t, err)
			next, changed, err := normalizeOpenAIOAuthWebSearchHistory(body, compactSearchAccount(), additional)
			require.NoError(t, err)
			require.False(t, changed)
			require.Equal(t, body, next)
		}
	}
}

func TestCompactWebSearchHistoryForwardPaths(t *testing.T) {
	for _, passthrough := range []bool{false, true} {
		for _, lite := range []bool{false, true} {
			t.Run(fmt.Sprintf("passthrough=%t/lite=%t", passthrough, lite), func(t *testing.T) {
				setup := newAstraOAuthSetup(t, passthrough)
				if lite {
					setup.c.Request.Header.Set(responsesLiteHeader, "true")
				}
				setup.upstream.resp = &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}},
					Body: io.NopCloser(strings.NewReader(codexCompletedSSE(`{"id":"resp_compact","status":"completed","output":[{"type":"compaction","id":"cmp_fixture","encrypted_content":"fixture"}],"usage":{"input_tokens":1,"output_tokens":1}}`)))}
				_, err := setup.svc.Forward(context.Background(), setup.c, setup.account, []byte(compactSearchFixture))
				require.NoError(t, err)
				requireCompactSearchContract(t, setup.upstream.lastBody, lite)
				items := gjson.GetBytes(setup.upstream.lastBody, "input").Array()
				require.Equal(t, "compaction_trigger", items[len(items)-1].Get("type").String())
			})
		}
	}
}

func TestOAuthWebSearchHistoryOrdinaryTurnForwardPaths(t *testing.T) {
	for _, passthrough := range []bool{false, true} {
		for _, lite := range []bool{false, true} {
			t.Run(fmt.Sprintf("passthrough=%t/lite=%t", passthrough, lite), func(t *testing.T) {
				setup := newAstraOAuthSetup(t, passthrough)
				if lite {
					setup.c.Request.Header.Set(responsesLiteHeader, "true")
				}
				body, err := sjson.SetRawBytes([]byte(turnSearchFixture), "tools", []byte(`[]`))
				require.NoError(t, err)
				setup.upstream.resp = &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}},
					Body: io.NopCloser(strings.NewReader(codexCompletedSSE(`{"id":"resp_turn","status":"completed","output":[{"type":"message","id":"msg_fixture","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":1,"output_tokens":1}}`)))}
				_, err = setup.svc.Forward(context.Background(), setup.c, setup.account, body)
				require.NoError(t, err)
				sent := setup.upstream.lastBody
				tools := gjson.GetBytes(sent, "tools")
				if lite {
					tools = gjson.GetBytes(sent, `input.#(type=="additional_tools").tools`)
				}
				require.True(t, tools.Get(`#(type=="web_search")`).Exists(), "forwarded body: %s", sent)
				require.Equal(t, "none", gjson.GetBytes(sent, "tool_choice").String())
				searches := gjson.GetBytes(sent, `input.#(type=="web_search_call")#`).Array()
				require.Len(t, searches, 2)
				require.Equal(t, "https://example.com/reference?a=1&b=2", searches[0].Get("action.sources.0.url").String())
				require.Equal(t, "bridged", searches[1].Get("action.query").String())
			})
		}
	}
}

func TestCompactWebSearchHistoryWebSocketAndLegacyScope(t *testing.T) {
	for _, lite := range []bool{false, true} {
		body, err := sjson.SetBytes([]byte(compactSearchFixture), "type", "response.create")
		require.NoError(t, err)
		for _, legacy := range []bool{false, true} {
			next, _, err := normalizeOpenAIResponsesCompatibilityBodyWithOptions(body, compactSearchAccount(), openAIResponsesCompatibilityOptions{ResponsesLite: lite, Compact: legacy})
			require.NoError(t, err)
			if legacy {
				require.False(t, gjson.GetBytes(next, "tools").Exists())
				require.False(t, gjson.GetBytes(next, `input.#(type=="additional_tools")`).Exists())
				continue
			}
			requireCompactSearchContract(t, next, lite)
			items := gjson.GetBytes(next, "input").Array()
			require.Equal(t, "compaction_trigger", items[len(items)-1].Get("type").String())
			again, _, err := normalizeOpenAIResponsesWebSocketCompatibilityBody(next, compactSearchAccount(), lite)
			require.NoError(t, err)
			require.Equal(t, next, again)
		}
		turn, err := sjson.SetBytes([]byte(turnSearchFixture), "type", "response.create")
		require.NoError(t, err)
		next, changed, err := normalizeOpenAIResponsesWebSocketCompatibilityBody(turn, compactSearchAccount(), lite)
		require.NoError(t, err)
		require.True(t, changed)
		tools := gjson.GetBytes(next, "tools")
		if lite {
			tools = gjson.GetBytes(next, `input.#(type=="additional_tools").tools`)
		}
		require.True(t, tools.Get(`#(type=="web_search")`).Exists())
	}
}

// Codex local compaction replays hosted web_search_call history with tools:[];
// ChatGPT then fails with "response protection is unavailable" (#7927).
const openAIWebSearchHistoryCompactionBody = `{"model":"gpt-5.5","instructions":"x","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"look it up"}]},{"type":"web_search_call","id":"ws_123","status":"completed","action":{"type":"search","query":"kwin inputmethod"}},{"type":"message","role":"assistant","content":[{"type":"output_text","text":"found"}]},{"type":"message","role":"user","content":[{"type":"input_text","text":"summarize"}]}],"tools":[],"tool_choice":"auto","parallel_tool_calls":false,"stream":true,"store":false}`

func TestOAuthWebSearchHistoryToolAcrossPaths(t *testing.T) {
	oauth := &Account{Platform: PlatformOpenAI, Type: AccountTypeOAuth}
	transform := func(compact bool) func([]byte) ([]byte, bool, error) {
		return func(b []byte) ([]byte, bool, error) {
			var req map[string]any
			if err := json.Unmarshal(b, &req); err != nil {
				return nil, false, err
			}
			result := applyCodexOAuthTransform(req, true, compact)
			out, err := json.Marshal(req)
			return out, result.Modified, err
		}
	}
	tests := []struct {
		name      string
		normalize func([]byte) ([]byte, bool, error)
		inject    bool
	}{
		{"transformed OAuth", transform(false), true},
		{"transformed OAuth compact", transform(true), false},
		{"OAuth websocket", func(b []byte) ([]byte, bool, error) {
			return normalizeOpenAIResponsesWebSocketCompatibilityBody(b, oauth, false)
		}, true},
		{"OAuth passthrough compact", func(b []byte) ([]byte, bool, error) {
			return normalizeOpenAIResponsesCompatibilityBodyWithOptions(b, oauth, openAIResponsesCompatibilityOptions{Compact: true})
		}, false},
		{"API key websocket", func(b []byte) ([]byte, bool, error) {
			return normalizeOpenAIResponsesWebSocketCompatibilityBody(b, &Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey}, false)
		}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, _, err := tt.normalize([]byte(openAIWebSearchHistoryCompactionBody))
			require.NoError(t, err)
			require.Equal(t, "web_search_call", gjson.GetBytes(out, "input.1.type").String())
			if !tt.inject {
				require.False(t, gjsonToolsContainWebSearch(gjson.GetBytes(out, "tools")))
				return
			}
			tools := gjson.GetBytes(out, "tools").Array()
			require.Len(t, tools, 1)
			require.Equal(t, "web_search", tools[0].Get("type").String())
			require.False(t, tools[0].Get("external_web_access").Bool())
			require.True(t, tools[0].Get("external_web_access").Exists())
			require.Equal(t, "none", gjson.GetBytes(out, "tool_choice").String())
		})
	}
}

func TestEnsureOpenAIOAuthWebSearchToolForHistory(t *testing.T) {
	const (
		user    = `{"type":"message","role":"user","content":[{"type":"input_text","text":"q"}]}`
		search  = `{"type":"web_search_call","id":"ws_1","status":"completed","action":{"type":"search","query":"q"}}`
		trigger = `{"type":"compaction_trigger"}`
		history = `[` + user + `,` + search + `]`
	)
	tests := []struct {
		name       string
		body       string
		lite       bool
		changed    bool
		toolsPath  string
		toolCount  int
		toolChoice string
		itemTypes  []string
	}{
		{"tools absent", `{"input":` + history + `}`, false, true, "tools", 1, "none", nil},
		{"tools null", `{"input":` + history + `,"tools":null,"tool_choice":null}`, false, true, "tools", 1, "none", nil},
		{"explicit none kept", `{"input":` + history + `,"tools":[],"tool_choice":"none"}`, false, true, "tools", 1, "none", nil},
		{"required not rewritten", `{"input":` + history + `,"tools":[],"tool_choice":"required"}`, false, true, "tools", 1, "required", nil},
		{"caller tools keep choice", `{"input":` + history + `,"tools":[{"type":"function","name":"echo"}],"tool_choice":"auto"}`, false, true, "tools", 2, "auto", nil},
		{"web_search already declared", `{"input":` + history + `,"tools":[{"type":"web_search"}]}`, false, false, "", 0, "", nil},
		{"web_search_preview declared", `{"input":` + history + `,"tools":[{"type":"web_search_preview"}]}`, false, false, "", 0, "", nil},
		{"declared via additional_tools", `{"input":[{"type":"additional_tools","tools":[{"type":"web_search"}]},` + search + `]}`, false, false, "", 0, "", nil},
		{"no web_search_call item", `{"input":[{"type":"message","role":"user","content":"web_search_call"}],"tools":[]}`, false, false, "", 0, "", nil},
		{"string input", `{"input":"web_search_call"}`, false, false, "", 0, "", nil},
		{"lite inserts before compaction trigger", `{"input":[` + user + `,` + search + `,` + trigger + `]}`, true, true, "input.2.tools", 1, "none",
			[]string{"message", "web_search_call", "additional_tools", "compaction_trigger"}},
		{"lite appends without trigger", `{"input":` + history + `,"tool_choice":"auto"}`, true, true, "input.2.tools", 1, "none",
			[]string{"message", "web_search_call", "additional_tools"}},
		{"lite extends caller additional_tools", `{"input":[{"type":"additional_tools","role":"developer","tools":[{"type":"function","name":"echo"}]},` + search + `,` + trigger + `],"tool_choice":"auto"}`, true, true, "input.0.tools", 2, "auto",
			[]string{"additional_tools", "web_search_call", "compaction_trigger"}},
		{"lite fills empty additional_tools", `{"input":[{"type":"additional_tools","role":"developer"},` + search + `]}`, true, true, "input.0.tools", 1, "none",
			[]string{"additional_tools", "web_search_call"}},
		{"lite keeps top-level tools untouched", `{"input":` + history + `,"tools":[{"type":"function","name":"echo"}]}`, true, true, "input.2.tools", 1, "",
			[]string{"message", "web_search_call", "additional_tools"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, changed, err := ensureOpenAIOAuthWebSearchToolForHistoryBody([]byte(tt.body), tt.lite)
			require.NoError(t, err)
			require.Equal(t, tt.changed, changed)
			var req map[string]any
			require.NoError(t, json.Unmarshal([]byte(tt.body), &req))
			require.Equal(t, tt.changed, ensureOpenAIOAuthWebSearchToolForHistory(req, tt.lite))
			if !tt.changed {
				require.JSONEq(t, tt.body, string(out))
				return
			}
			require.True(t, gjson.ValidBytes(out))
			tools := gjson.GetBytes(out, tt.toolsPath).Array()
			require.Len(t, tools, tt.toolCount)
			require.Equal(t, "web_search", tools[len(tools)-1].Get("type").String())
			require.Equal(t, tt.toolChoice, gjson.GetBytes(out, "tool_choice").String())
			if tt.lite {
				require.False(t, gjsonToolsContainWebSearch(gjson.GetBytes(out, "tools")), "Lite rejects top-level hosted tools")
				var types []string
				for _, item := range gjson.GetBytes(out, "input").Array() {
					types = append(types, item.Get("type").String())
				}
				require.Equal(t, tt.itemTypes, types)
			}

			// The map variant used by the Codex transform must agree.
			mapOut, err := json.Marshal(req)
			require.NoError(t, err)
			require.JSONEq(t, string(out), string(mapOut))
		})
	}
}

func TestEnsureOpenAIOAuthWebSearchToolForHistoryDoesNotShareToolMap(t *testing.T) {
	first := map[string]any{"input": []any{map[string]any{"type": "web_search_call"}}}
	second := map[string]any{"input": []any{map[string]any{"type": "web_search_call"}}}
	require.True(t, ensureOpenAIOAuthWebSearchToolForHistory(first, false))
	require.True(t, ensureOpenAIOAuthWebSearchToolForHistory(second, false))
	firstTools, ok := first["tools"].([]any)
	require.True(t, ok)
	firstTool, ok := firstTools[0].(map[string]any)
	require.True(t, ok)
	firstTool["external_web_access"] = true
	secondTools, ok := second["tools"].([]any)
	require.True(t, ok)
	secondTool, ok := secondTools[0].(map[string]any)
	require.True(t, ok)
	require.Equal(t, false, secondTool["external_web_access"])
	require.Equal(t, false, openAIWebSearchHistoryTool["external_web_access"])
}
