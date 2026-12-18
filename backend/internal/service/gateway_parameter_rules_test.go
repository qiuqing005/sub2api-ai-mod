//go:build unit

package service

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func sampleGatewayRules() *GatewayEnhancements {
	p := defaultGatewayEnhancements()
	p.ClaudeCachePrefix = true
	p.RebindPolicy = "hard"
	p.SubagentAffinity = "parent"
	p.ModelRebind["m-small"] = "fixed"
	p.RulesEnabled = true
	p.Rules = []GatewayRule{
		{ID: "effort", Name: "default", Enabled: true, Model: "m-*", Priority: 1, Protocol: "responses", Action: "default", Path: "reasoning.effort", Value: `"high"`},
		{ID: "clean", Name: "web", Enabled: true, Model: "*", Platform: "grok", ChannelID: 42, Header: "User-Agent", HeaderValue: "test", WhenPath: "stream", WhenValue: "true", Action: "delete", Path: "tools.*.external_web_access"},
		{ID: "set", Name: "set strict", Enabled: true, Model: "*", Action: "set", Path: "tools.*.strict", Value: "true"},
		{ID: "replace", Name: "keep low", Enabled: true, Model: "m-small", Action: "replace", Path: "temperature", From: "1", Value: "0.1", Priority: 20},
		{ID: "conflict", Name: "lower", Enabled: true, Model: "*", Action: "set", Path: "temperature", Value: "0.8", Priority: 10},
	}
	return p
}

func TestGatewayRulesPreviewPriorityAndAttempts(t *testing.T) {
	ctx := context.Background()
	repo := &authSourceDefaultsRepoStub{values: map[string]string{}}
	s := NewSettingService(repo, &config.Config{})
	p := sampleGatewayRules()
	require.NoError(t, s.UpdateSettings(ctx, &SystemSettings{GatewayEnhancements: p}))
	require.Equal(t, *p, gatewayEnhancements(ctx, s))
	input := GatewayRuleInput{
		Model: "m-small", Protocol: "responses", Platform: "grok", ChannelID: 42,
		Headers: map[string]string{"user-agent": "test"},
		Body:    json.RawMessage(`{"model":"mapped","input":[{"type":"function_call_output","call_id":"A","output":"x\\y"}],"temperature":1,"stream":true,"tools":[{"type":"web_search","external_web_access":false},{"type":"function","name":"f","parameters":{"type":"object"}}]}`),
	}
	original := string(input.Body)
	preview, err := PreviewGatewayRules(ctx, *p, input)
	require.NoError(t, err)
	require.Equal(t, []string{"replace", "effort", "clean", "set"}, preview.Hits)
	require.JSONEq(t, `{"model":"mapped","input":[{"type":"function_call_output","call_id":"A","output":"x\\y"}],"stream":true,"reasoning":{"effort":"high"},"temperature":0.1,"tools":[{"type":"web_search"},{"type":"function","name":"f","strict":true,"parameters":{"type":"object"}}]}`, string(preview.Body))
	require.Zero(t, s.GatewayRuleHits()["clean"])
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("POST", "/v1/responses", nil)
	c.Request.Header.Set("User-Agent", "test")
	apply := func(platform string, channel int64, key *APIKey) []byte {
		return s.ApplyGatewayRules(c, key, &Account{Platform: platform}, ChannelMappingResult{ChannelID: channel}, input.Model, input.Protocol, input.Body)
	}
	require.Equal(t, []byte(preview.Body), apply("grok", 42, nil))
	require.Contains(t, string(apply("openai", 42, nil)), "external_web_access")
	require.Contains(t, string(apply("grok", 41, nil)), "external_web_access")
	c.Request.Header.Del("User-Agent")
	require.NotContains(t, string(apply("grok", 42, &APIKey{Group: &Group{MaxReasoningEffort: "low"}})), "effort")
	require.EqualValues(t, 1, s.GatewayRuleHits()["clean"])
	require.Equal(t, original, string(input.Body))
	require.NoError(t, s.UpdateSettings(ctx, &SystemSettings{}))
	restart := NewSettingService(repo, &config.Config{})
	require.NoError(t, restart.loadMemorySettings(ctx))
	require.Equal(t, *p, gatewayEnhancements(ctx, restart))
	p.RulesEnabled = false
	require.NoError(t, s.UpdateSettings(ctx, &SystemSettings{GatewayEnhancements: p}))
	require.Same(t, &input.Body[0], &apply("grok", 42, nil)[0])
}

func TestGatewayRulesRejectInvalidAndKeepPrevious(t *testing.T) {
	for _, path := range []string{"model", "stream", "messages.0.content", "input.0", "tools.*.name", "service_tier", "metadata.user_id", "n", "url", "tools.0.parameters", "user"} {
		p := sampleGatewayRules()
		p.Rules[1].Path = path
		require.Error(t, p.validate(), path)
	}
	p := sampleGatewayRules()
	p.Rules[0].Header = "Authorization"
	require.Error(t, p.validate())
	p.Rules[0].Header = ""
	p.Rules[0].Path = "max_output_tokens"
	for _, value := range []string{"999999999999", "-1", "0.2", "{}", "null", `"99"`, "1,2"} {
		p.Rules[0].Value = value
		require.Error(t, p.validate(), value)
	}
	p = sampleGatewayRules()
	p.Rules[0].Model = "m*r"
	require.Error(t, p.validate())
	p = sampleGatewayRules()
	p.ModelRebind["a*"] = "unknown"
	require.Error(t, p.validate())
	s := NewSettingService(memoryWriteFailure{SettingRepository: &authSourceDefaultsRepoStub{values: map[string]string{}}}, &config.Config{})
	require.Error(t, s.UpdateSettings(context.Background(), &SystemSettings{GatewayEnhancements: sampleGatewayRules()}))
	require.False(t, gatewayEnhancements(context.Background(), s).RulesEnabled)
}

func TestGatewayRulesBoundedFallbackAndNested(t *testing.T) {
	p := sampleGatewayRules()
	p.Rules = []GatewayRule{{ID: "r", Name: "r", Enabled: true, Model: "*", Path: "generationConfig.thinkingConfig.thinkingLevel", Action: "default", Value: `"HIGH"`}}
	snap := newGatewayPolicy(p, nil)
	ctx, done := httputil.WithRequestBodyMemoryBudget(context.Background(), httputil.NewBodyMemoryBudget(128))
	defer done()
	large := GatewayRuleInput{Body: json.RawMessage(`{"contents":"` + strings.Repeat("x", 1<<20) + `"}`)}
	out, err := snap.rewrite(ctx, large, nil, false)
	require.ErrorIs(t, err, httputil.ErrRequestBodyMemoryBudget)
	require.Same(t, &out.Body[0], &large.Body[0])
	s := &SettingService{}
	s.gatewayPolicy.Store(snap)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequestWithContext(ctx, "POST", "/", nil)
	require.Equal(t, []byte(large.Body), s.ApplyGatewayRules(c, nil, &Account{}, ChannelMappingResult{}, "m", "gemini", large.Body))
	require.Zero(t, s.GatewayRuleHits()["r"])
	out, err = snap.rewrite(context.Background(), GatewayRuleInput{Body: json.RawMessage(`{"generationConfig":{}}`)}, nil, false)
	require.NoError(t, err)
	require.JSONEq(t, `{"generationConfig":{"thinkingConfig":{"thinkingLevel":"HIGH"}}}`, string(out.Body))
}

func TestGatewayRulesAttemptLifetimeAndIsolation(t *testing.T) {
	p := sampleGatewayRules()
	p.Rules = p.Rules[1:2]
	s := &SettingService{}
	s.gatewayPolicy.Store(newGatewayPolicy(p, nil))
	budget := httputil.NewBodyMemoryBudget(256)
	ctx, release := httputil.WithRequestBodyMemoryBudget(context.Background(), budget)
	defer release()
	require.NoError(t, httputil.ReserveRequestBodyMemory(ctx, 20))
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequestWithContext(ctx, "GET", "/v1/responses", nil)
	c.Request.Header.Set("User-Agent", "test")
	const original = `{"type":"response.create","stream":true,"tools":[{"type":"web_search","external_web_access":true}]}`
	body := []byte(original)
	for i := 0; i < 100; i++ {
		rewritten := s.ApplyGatewayRules(c, nil, &Account{Platform: "grok"}, ChannelMappingResult{ChannelID: 42}, "model", "responses", body)
		require.NotContains(t, string(rewritten), "external_web_access")
		_, held := budget.Snapshot()
		require.EqualValues(t, 20+len(rewritten), held)
	}
	next := s.ApplyGatewayRules(c, nil, &Account{Platform: "openai"}, ChannelMappingResult{ChannelID: 42}, "model", "responses", body)
	require.Equal(t, original, string(next))
	_, held := budget.Snapshot()
	require.EqualValues(t, 20, held)
	require.EqualValues(t, 100, s.GatewayRuleHits()["clean"])
}

func TestGatewayRulesRawRelayTurns(t *testing.T) {
	s := &SettingService{}
	p := sampleGatewayRules()
	p.Rules = p.Rules[:1]
	s.gatewayPolicy.Store(newGatewayPolicy(p, nil))
	const first = `{"type":"response.create","model":"m-small","input":"hi"}`
	h := startRawRelayWS(t, nil, nil, first, func(l *rawRelayWSHookLog, c *gin.Context) *OpenAIWSIngressHooks {
		hooks := l.hooks(c)
		hooks.MapRequestModel = func(int, string) (string, error) { return "mapped", nil }
		hooks.ApplyRequestRules = func(turn int, frame []byte) []byte {
			return s.ApplyGatewayRules(c, nil, &Account{}, ChannelMappingResult{}, "m-small", "responses", frame)
		}
		return hooks
	})
	require.JSONEq(t, `{"type":"response.create","model":"mapped","input":"hi","reasoning":{"effort":"high"}}`, string(rawRelayRecv(t, h.upstream.frames)))
	up := rawRelayRecv(t, h.upstream.conns)
	h.send(t, up, `{"type":"response.completed","response":{"id":"resp_1","usage":{"input_tokens":1,"output_tokens":1}}}`)
	h.clientReads(t)
	h.send(t, h.client, `{"type":"session.update","session":{"model":"m-small"}}`)
	require.NotContains(t, string(rawRelayRecv(t, h.upstream.frames)), "reasoning")
	require.EqualValues(t, 1, s.GatewayRuleHits()["effort"])
}
