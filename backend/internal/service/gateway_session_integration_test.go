//go:build unit

package service

import (
	"context"
	"encoding/json"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSessionRoutingGeminiDigestHonorsManualDetach(t *testing.T) {
	ctx := context.Background()
	store := NewDigestSessionStore()
	defer store.Close()
	for _, key := range []string{"gemini:abc", GenerateGeminiDigestSessionKey("prefix", "uuid")} {
		cache := &schedulerTestGatewayCache{sessionBindings: map[string]int64{key: 42}}
		g := &GatewayService{digestStore: store, cache: cache}
		require.NoError(t, g.SaveGeminiSession(ctx, 7, "prefix", "u1", "uuid", 42, "", key))
		_, owner, _, found := g.FindGeminiSession(ctx, 7, "prefix", "u1")
		require.True(t, found)
		require.EqualValues(t, 42, owner)
		delete(cache.sessionBindings, key)
		_, _, _, found = g.FindGeminiSession(ctx, 7, "prefix", "u1")
		require.False(t, found)
		cache.sessionBindings[key] = 43
		_, _, _, found = g.FindGeminiSession(ctx, 7, "prefix", "u1")
		require.False(t, found)
	}
}

func TestGatewayRulesWSHistoryKeepsOriginalAllocation(t *testing.T) {
	const raw = `{"input":[{"type":"message","content":"keep"}]}`
	var history []json.RawMessage
	for i := 0; i < 20; i++ {
		item := `{"input":[{"type":"message","content":"keep` + strconv.Itoa(i) + `"}]}`
		src := []byte(item)
		rewrite := []byte(`{"temperature":1,` + item[1:])
		items, exists, err := buildOpenAIWSReplayInputSequence(history, i > 0, openAIWSRuleReplaySource(rewrite, src), i > 0)
		require.NoError(t, err)
		require.True(t, exists)
		require.Len(t, items, i+1)
		require.Same(t, &src[10], &items[len(items)-1][0])
		history = items
	}
	cleaned := []byte(`{"input":[]}`)
	require.Same(t, &cleaned[0], &openAIWSRuleReplaySource(cleaned, []byte(raw))[0])
}

func TestSessionRoutingTerminalGateAndCooldown(t *testing.T) {
	for _, policy := range []string{"fixed", "always", "hard", "legacy"} {
		t.Run(policy, func(t *testing.T) {
			cache := &schedulerTestGatewayCache{sessionBindings: map[string]int64{"s": 1}}
			g := &GatewayService{settingService: routingSettings(policy, "legacy", nil), cache: cache}
			ctx, _ := WithGatewayTokenRequestPricing(context.Background())
			ctx = g.WithSessionRouting(ctx, "gemini")
			require.NoError(t, g.bindGatewayStickySessionDuringSelection(ctx, nil, "s", 2))
			if policy == "legacy" {
				require.EqualValues(t, 2, cache.sessionBindings["s"])
				return
			}
			require.EqualValues(t, 1, cache.sessionBindings["s"])
			ag := &AntigravityGatewayService{cache: cache}
			ag.clearStickySession(ctx, 0, "s")
			require.Empty(t, cache.deletedSessions)
			RecordSessionRoutingFailure(ctx, 1, &UpstreamFailoverError{StatusCode: 503})
			require.NoError(t, g.BindStickySessionAfterProfitAdmission(ctx, nil, "s", 2))
			if policy == "always" {
				require.EqualValues(t, 2, cache.sessionBindings["s"])
				return
			}
			require.EqualValues(t, 1, cache.sessionBindings["s"])
			require.False(t, g.ReleaseStickySessionAfterCommittedNoContent(ctx, nil, "s", 1, newAntigravityCompatCommittedNoContentError("no output")))
			RecordSessionRoutingFailure(ctx, 1, &UpstreamFailoverError{StatusCode: 401})
			require.NoError(t, g.BindStickySessionAfterProfitAdmission(ctx, nil, "s", 2))
			require.EqualValues(t, map[string]int64{"hard": 2, "fixed": 1}[policy], cache.sessionBindings["s"])
		})
	}
}
