//go:build unit

package service

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/Wei-Shaw/sub2api/internal/pkg/claude"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func claudePrefixService(t *testing.T, enabled bool, settings map[string]string) *GatewayService {
	t.Helper()
	resetGatewayForwardingSettingsCacheForTest(t)
	cfg := &config.Config{}
	s := NewSettingService(&gatewayTTLSettingRepo{data: settings}, cfg)
	policy := defaultGatewayEnhancements()
	policy.ClaudeCachePrefix = enabled
	s.gatewayPolicy.Store(newGatewayPolicy(policy, nil))
	return &GatewayService{cfg: cfg, settingService: s}
}

func claudePrefixForward(t *testing.T, svc *GatewayService, account *Account, body string, chat bool) (gjson.Result, string, string) {
	t.Helper()
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	path := "/v1/responses"
	if chat {
		path = "/v1/chat/completions"
	}
	c.Request = httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	stream := strings.Replace(namespaceToolAnthropicStream(), `"input_tokens":10`, `"input_tokens":10,"cache_read_input_tokens":42,"cache_creation_input_tokens":8`, 1)
	up := &anthropicHTTPUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(stream)),
	}}
	svc.httpUpstream = up
	forward := svc.ForwardAsResponses
	if chat {
		forward = svc.ForwardAsChatCompletions
	}
	result, err := forward(context.Background(), c, account, []byte(body), nil)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, 42, result.Usage.CacheReadInputTokens)
	require.Equal(t, 8, result.Usage.CacheCreationInputTokens)
	require.Equal(t, 5, result.Usage.OutputTokens)
	require.NotNil(t, up.lastReq)
	return gjson.ParseBytes(up.lastBody), getHeaderRaw(up.lastReq.Header, "anthropic-beta"), rec.Body.String()
}

const claudePrefixBody = `{"model":"public","instructions":"  root  ","reasoning":{"effort":"xhigh"},
 "tools":[{"type":"function","name":"first","cache_control":{"type":"ephemeral","ttl":"1h"}}],
 "input":[{"role":"developer","content":"leading"},{"role":"user","content":"start"},
 {"type":"additional_tools","tools":[{"type":"namespace","name":"codex_app","tools":[
 {"type":"function","name":"read_thread","parameters":{"type":"object","properties":{"n":{"type":"integer"}}}}]}]},
 {"role":"system","content":[{"type":"input_text","text":"later","cache_control":{"type":"ephemeral","ttl":"5m"}}]},
 {"type":"function_call","namespace":"codex_app","name":"read_thread","call_id":"call_1","arguments":"{}"},
 {"role":"developer","content":"after call"},{"type":"function_call_output","call_id":"call_1","output":"done"}]}`

func TestClaudeCachePrefixForwardResponses(t *testing.T) {
	for _, accountType := range []string{AccountTypeAPIKey, AccountTypeOAuth} {
		for _, stream := range []bool{false, true} {
			t.Run(accountType+map[bool]string{true: "/stream", false: "/buffered"}[stream], func(t *testing.T) {
				svc := claudePrefixService(t, true, map[string]string{SettingKeyRewriteMessageCacheControl: "false"})
				account := &Account{ID: 10, Platform: PlatformAnthropic, Type: accountType,
					Credentials: map[string]any{"api_key": "fixture", "access_token": "fixture", "model_mapping": map[string]any{"public": "claude-opus-5-5"}}}
				body := claudePrefixBody
				if account.IsOAuth() {
					body = strings.Replace(body, "public", "claude-opus-5-5", 1)
				}
				if stream {
					body = `{"stream":true,` + body[1:]
				}
				wire, beta, response := claudePrefixForward(t, svc, account, body, false)
				for _, token := range []string{claudeMidSystemBeta, claude.BetaMidConversationToolChanges, claude.BetaInlineTools} {
					require.Equal(t, 1, strings.Count(beta, token), beta)
				}
				require.Equal(t, "claude-opus-5-5", wire.Get("model").String())
				require.Equal(t, "xhigh", wire.Get("output_config.effort").String())
				require.Len(t, wire.Get("tools").Array(), 1)
				require.Equal(t, "first", wire.Get("tools.0.name").String())
				require.Equal(t, "1h", wire.Get("tools.0.cache_control.ttl").String())
				sys := wire.Get("system").Array()
				require.GreaterOrEqual(t, len(sys), 2)
				require.Equal(t, "  root  ", sys[len(sys)-2].Get("text").String())
				require.Equal(t, "leading", sys[len(sys)-1].Get("text").String())
				if account.IsOAuth() {
					require.Contains(t, sys[0].Get("text").String(), "x-anthropic-billing-header")
				}
				require.JSONEq(t, `["user","system","assistant","user","system"]`, wire.Get("messages.#.role").Raw)
				require.Equal(t, "tool_addition", wire.Get("messages.1.content.0.type").String())
				require.Equal(t, "tool_definition", wire.Get("messages.1.content.0.tool.type").String())
				require.Equal(t, "codex_app__read_thread", wire.Get("messages.1.content.0.tool.definition.name").String())
				require.Equal(t, "integer", wire.Get("messages.1.content.0.tool.definition.input_schema.properties.n.type").String())
				require.Equal(t, "later", wire.Get("messages.1.content.1.text").String())
				require.Equal(t, "5m", wire.Get("messages.1.content.1.cache_control.ttl").String())
				require.Equal(t, "codex_app__read_thread", wire.Get("messages.2.content.0.name").String())
				require.Equal(t, "call_1", wire.Get("messages.3.content.0.tool_use_id").String())
				require.Equal(t, "after call", wire.Get("messages.4.content.0.text").String())
				require.Contains(t, response, `"namespace":"codex_app"`)
				require.Contains(t, response, `"name":"read_thread"`)
			})
		}
	}
}

func TestClaudeCachePrefixForwardChat(t *testing.T) {
	svc := claudePrefixService(t, true, nil)
	account := &Account{ID: 11, Platform: PlatformAnthropic, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "fixture"}}
	wire, beta, _ := claudePrefixForward(t, svc, account, `{"model":"claude-sonnet-5-5","cache_control":{"type":"ephemeral","ttl":"5m"},
	"messages":[{"role":"system","content":"first"},{"role":"user","content":"hello"},
	{"role":"assistant","content":"ack"},{"role":"developer","content":[{"type":"text","text":"one"},{"type":"text","text":"two","cache_control":{"type":"ephemeral","ttl":"1h"}}]},
	{"role":"user","content":"next"},{"role":"assistant","content":"ok"}]}`, true)
	require.True(t, containsBetaToken(beta, claudeMidSystemBeta))
	require.False(t, containsBetaToken(beta, claude.BetaInlineTools))
	require.JSONEq(t, `["user","assistant","user","system","assistant"]`, wire.Get("messages.#.role").Raw)
	require.JSONEq(t, `["one","two"]`, wire.Get("messages.3.content.#.text").Raw)
	require.Equal(t, "1h", wire.Get("messages.3.content.1.cache_control.ttl").String())
	require.Equal(t, "5m", wire.Get("cache_control.ttl").String())
}

func TestClaudeCachePrefixFallback(t *testing.T) {
	for _, tc := range []struct {
		name, model, policy, override string
		off, mid                      bool
	}{
		{name: "disabled", model: "claude-opus-5-5", off: true},
		{name: "legacy", model: "claude-sonnet-4-6"},
		{name: "sonnet5", model: "claude-sonnet-5", mid: true},
		{name: "filter", model: "claude-opus-5-5", policy: `{"rules":[{"action":"filter","scope":"all","beta_token":"inline-tools-2026-09-15"}]}`, mid: true},
		{name: "block tools only", model: "claude-opus-5-5", policy: `{"rules":[{"action":"block","scope":"all","beta_token":"inline-tools-2026-09-15"}]}`, mid: true},
		{name: "block", model: "claude-opus-5-5", policy: `{"rules":[{"action":"block","scope":"all","beta_token":"mid-conversation-system-2026-04-07"}]}`},
		{name: "override", model: "claude-opus-5-5", override: "custom-beta"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := claudePrefixService(t, !tc.off, map[string]string{SettingKeyBetaPolicySettings: tc.policy})
			account := &Account{ID: 12, Platform: PlatformAnthropic, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "fixture"}}
			if tc.override != "" {
				account.Credentials[credKeyHeaderOverrideEnabled] = true
				account.Credentials[credKeyHeaderOverrides] = map[string]any{"anthropic-beta": tc.override}
			}
			body := strings.Replace(claudePrefixBody, "public", tc.model, 1)
			wire, beta, _ := claudePrefixForward(t, svc, account, body, false)
			require.Equal(t, tc.mid, containsBetaToken(beta, claudeMidSystemBeta))
			require.False(t, containsBetaToken(beta, claude.BetaInlineTools))
			require.NotContains(t, wire.Raw, "tool_addition")
			require.Equal(t, "codex_app__read_thread", wire.Get("tools.1.name").String())
			if tc.off {
				require.Equal(t, "root\n\nleading\n\nlater", wire.Get("system").String())
				require.JSONEq(t, `["user","assistant","user"]`, wire.Get("messages.#.role").Raw)
				require.Equal(t, "call_1", wire.Get("messages.1.content.0.id").String())
				require.Equal(t, "call_1", wire.Get("messages.2.content.0.tool_use_id").String())
				require.Equal(t, "done", wire.Get("messages.2.content.0.content").String())
				require.Equal(t, "<system-reminder>\nafter call\n</system-reminder>", wire.Get("messages.2.content.1.text").String())
			} else if !tc.mid {
				require.JSONEq(t, `["  root  ","leading","later","after call"]`, wire.Get("system.#.text").Raw)
				require.Equal(t, "5m", wire.Get("system.2.cache_control.ttl").String())
			}
		})
	}
}

func claudePrefixConvert(t *testing.T, raw string) (gjson.Result, apicompat.ResponsesClientToolMapping) {
	t.Helper()
	p := &apicompat.ClaudeCachePrefix{Source: []byte(raw), MidSystem: true, InlineTools: true}
	body, mapping, err := adaptResponsesClientToolsWithPrefix([]byte(raw), p)
	require.NoError(t, err)
	var req apicompat.ResponsesRequest
	require.NoError(t, json.Unmarshal(body, &req))
	out, err := apicompat.ResponsesToAnthropicRequestWithPrefix(&req, p)
	require.NoError(t, err)
	wire, err := json.Marshal(out)
	require.NoError(t, err)
	return gjson.ParseBytes(wire), mapping
}

func TestClaudeCachePrefixToolTimeline(t *testing.T) {
	const start = `{"model":"claude-opus-5-5","input":[
	{"type":"additional_tools","tools":[{"type":"function","name":"base"}]},
	{"role":"user","content":"one"}`
	before, _ := claudePrefixConvert(t, start+`]}`)
	wire, mapping := claudePrefixConvert(t, start+`,
	{"type":"additional_tools","tools":[{"type":"custom","name":"edit"}]},
	{"role":"assistant","content":"ack"},{"role":"user","content":"two"},
	{"type":"additional_tools","tools":[{"type":"custom","name":"edit"}]},
	{"role":"assistant","content":"ack"},{"role":"user","content":"three"},
	{"type":"additional_tools","tools":[{"type":"function","name":"edit","description":"changed"}]}]}`)
	require.Equal(t, before.Get("tools").Raw, wire.Get("tools").Raw)
	require.Equal(t, before.Get("messages.0").Raw, wire.Get("messages.0").Raw)
	require.False(t, mapping.CustomTools["edit"])
	require.Equal(t, 2, strings.Count(wire.Raw, `"tool_addition"`))
	require.Equal(t, "tool_removal", wire.Get("messages.6.content.0.type").String())
	require.Equal(t, "edit", wire.Get("messages.6.content.0.tool.name").String())
	require.Equal(t, "changed", wire.Get("messages.6.content.1.tool.definition.description").String())
}

func TestClaudeCachePrefixOAuthToolReplacement(t *testing.T) {
	svc := claudePrefixService(t, true, nil)
	account := &Account{ID: 17, Platform: PlatformAnthropic, Type: AccountTypeOAuth, Credentials: map[string]any{"access_token": "fixture"}}
	wire, _, _ := claudePrefixForward(t, svc, account, `{"model":"claude-opus-5-5",
	"tools":[{"type":"function","name":"session_read","description":"original"}],
	"input":[{"role":"user","content":"one"},
	{"type":"additional_tools","tools":[{"type":"function","name":"session_read","description":"updated"}]},
	{"type":"function_call","name":"session_read","arguments":"{}","call_id":"call_a"},
	{"type":"function_call_output","output":"ok","call_id":"call_a"}]}`, false)
	require.Equal(t, "original", wire.Get("tools.0.description").String())
	require.Equal(t, "updated", wire.Get("messages.1.content.1.tool.definition.description").String())
	for _, path := range []string{"tools.0.name", "messages.1.content.0.tool.name", "messages.1.content.1.tool.definition.name", "messages.2.content.0.name"} {
		require.Equal(t, "cc_ses_read", wire.Get(path).String(), path)
	}
}

func TestClaudeCachePrefixPinnedTools(t *testing.T) {
	const first = `{"model":"claude-opus-4-8","input":[{"role":"user","content":"hi"},{"role":"assistant","content":"ok"},
	{"type":"additional_tools","tools":[{"type":"custom","name":"edit"}]}`
	for _, suffix := range []string{
		`]}`,
		`,{"role":"user","content":"next"}],"tool_choice":"none"}`,
		`,{"role":"user","content":"next"}],"tool_choice":{"type":"custom","name":"edit"}}`,
		`,{"type":"custom_tool_call","name":"edit","call_id":"call_a","input":"patch"},{"type":"custom_tool_call_output","call_id":"call_a","output":"ok"}]}`,
	} {
		wire, mapping := claudePrefixConvert(t, first+suffix)
		require.Equal(t, "edit", wire.Get("tools.0.name").String())
		require.NotContains(t, wire.Raw, "tool_addition")
		require.True(t, mapping.CustomTools["edit"])
	}
	p := &apicompat.ClaudeCachePrefix{}
	_, _, err := adaptResponsesClientToolsWithPrefix([]byte(`{"tools":[{"type":"function","name":"ns__read"}],
	"input":[{"role":"user","content":"x"},{"type":"additional_tools","tools":[
	{"type":"namespace","name":"ns","tools":[{"type":"function","name":"read"}]}]}]}`), p)
	require.Error(t, err)
}

func TestClaudeCachePrefixNoNativeSupport(t *testing.T) {
	svc := claudePrefixService(t, true, nil)
	other := &Account{Platform: PlatformAnthropic, Type: AccountTypeAPIKey, Credentials: map[string]any{
		"model_mapping": map[string]any{"claude-public": "other-model"},
	}}
	require.Nil(t, svc.newClaudeCachePrefix(context.Background(), other, []byte(`{"model":"claude-public"}`), false))
	for _, account := range []*Account{
		{Platform: PlatformAnthropic, Type: AccountTypeAPIKey, Credentials: map[string]any{"base_url": "https://relay.example"}},
		{Platform: PlatformAnthropic, Type: AccountTypeOAuth, Extra: map[string]any{"custom_base_url_enabled": true}},
		{Platform: PlatformAnthropic, Type: AccountTypeServiceAccount},
		{Platform: PlatformAnthropic, Type: AccountTypeBedrock},
	} {
		p := svc.newClaudeCachePrefix(context.Background(), account, []byte(`{"model":"claude-opus-5-5"}`), false)
		state := svc.claudeCachePrefixFor(context.Background(), nil, account, "claude-opus-5-5", p)
		require.False(t, state.conversion.MidSystem)
		require.False(t, state.conversion.InlineTools)
	}
}
