package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func routingSettings(policy, affinity string, exceptions map[string]string) *SettingService {
	settings := &SettingService{}
	p := defaultGatewayEnhancements()
	p.RebindPolicy, p.SubagentAffinity = policy, affinity
	if exceptions != nil {
		p.ModelRebind = exceptions
	}
	settings.gatewayPolicy.Store(newGatewayPolicy(p, nil))
	return settings
}

func TestSessionRoutingModelExceptions(t *testing.T) {
	rules := map[string]string{
		"*": "always", "gpt-*": "fixed", "gpt-codex*": "hard", "gpt-codex-mini": "legacy",
	}
	svc := &OpenAIGatewayService{settingService: routingSettings("hard", "legacy", rules)}
	for model, want := range map[string]string{
		"": "hard", "gpt-codex-mini": "legacy", "gpt-codex-mini-plus": "hard", "gpt-codex": "hard",
		"gpt-other": "fixed", "GPT-OTHER": "always", "other": "always",
	} {
		ctx := svc.WithSessionRouting(context.Background(), model)
		require.Equal(t, want, routingFromContext(ctx).policy, model)
		require.Same(t, routingFromContext(ctx), routingFromContext(svc.WithSessionRouting(ctx, "mapped-upstream-model")))
	}
}

func TestSessionRoutingRebindAcrossGateways(t *testing.T) {
	auth := &UpstreamFailoverError{StatusCode: http.StatusUnauthorized}
	for _, tc := range []struct {
		name, policy string
		failure      *UpstreamFailoverError
		want         int64
	}{
		{"always on spillover", "always", nil, 2},
		{"fixed even after auth", "fixed", auth, 1},
		{"hard auth", "hard", auth, 2},
		{"hard account auth", "hard", &UpstreamFailoverError{Stage: GatewayFailureStageAccountAuth, Scope: GatewayFailureScopeAccount}, 2},
		{"hard quota", "hard", &UpstreamFailoverError{StatusCode: 429, ResponseBody: []byte(`{"error":{"type":"usage_limit_reached"}}`)}, 2},
		{"hard ws quota", "hard", &UpstreamFailoverError{ResponseBody: []byte(`{"response":{"error":{"code":"insufficient_quota"}}}`)}, 2},
		{"no evidence", "hard", nil, 1},
		{"temporary rate limit", "hard", &UpstreamFailoverError{StatusCode: 429, ResponseBody: []byte(`{"error":{"type":"rate_limit_exceeded"}}`)}, 1},
		{"transient refresh", "hard", &UpstreamFailoverError{Stage: GatewayFailureStageAccountAuth, Scope: GatewayFailureScopeAccount, Reason: GrokCredentialReasonRefreshTransient}, 1},
		{"provider auth", "hard", &UpstreamFailoverError{StatusCode: 401, Scope: GatewayFailureScopeProvider}, 1},
		{"request auth", "hard", &UpstreamFailoverError{StatusCode: 401, RequestScopedTransient: true}, 1},
		{"access denied", "hard", &UpstreamFailoverError{StatusCode: 403}, 1},
		{"temporary failure", "hard", &UpstreamFailoverError{StatusCode: 503}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cache := &schedulerTestGatewayCache{sessionBindings: map[string]int64{"session": 1, "openai:session": 1, "openai:old": 1}}
			settings := routingSettings(tc.policy, "legacy", nil)
			svc := &OpenAIGatewayService{cache: cache, settingService: settings}
			gateway := &GatewayService{cache: cache, settingService: settings}
			ctx := svc.WithSessionRouting(withOpenAILegacySessionHash(context.Background(), "old"), "gpt")
			RecordSessionRoutingFailure(ctx, 1, tc.failure)
			RecordSessionRoutingFailure(ctx, 3, auth)
			require.NoError(t, svc.deleteStickySessionAccountID(ctx, nil, "session"))
			require.NoError(t, svc.BindStickySession(ctx, nil, "session", 2))
			require.NoError(t, gateway.BindStickySessionAfterProfitAdmission(ctx, nil, "session", 2))
			require.Empty(t, cache.deletedSessions)
			require.Equal(t, map[string]int64{"session": tc.want, "openai:session": tc.want, "openai:old": tc.want}, cache.sessionBindings)
		})
	}
}

func TestSessionRoutingHardAccountSnapshot(t *testing.T) {
	for _, tc := range []struct {
		name string
		a    Account
		want int64
	}{
		{"soft pause", Account{Extra: map[string]any{"codex_5h_used_percent": 95}}, 1},
		{"exhausted", Account{Extra: map[string]any{"codex_5h_used_percent": 100}}, 2},
		{"window reset", Account{Extra: map[string]any{"codex_5h_used_percent": 100, "codex_5h_reset_at": time.Now().Add(-time.Hour).Format(time.RFC3339)}}, 1},
		{"privacy gate", Account{Status: StatusError, ErrorMessage: "Privacy not set"}, 1},
		{"revoked", Account{Status: StatusError, ErrorMessage: "Token revoked (401): revoked"}, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.a.ID, tc.a.Platform = 1, PlatformOpenAI
			cache := &schedulerTestGatewayCache{sessionBindings: map[string]int64{"openai:s": 1}}
			svc := &OpenAIGatewayService{cache: cache, settingService: routingSettings("hard", "legacy", nil), accountRepo: schedulerTestOpenAIAccountRepo{accounts: []Account{tc.a}}}
			require.NoError(t, svc.BindStickySession(svc.WithSessionRouting(context.Background(), "gpt"), nil, "s", 2))
			require.Equal(t, tc.want, cache.sessionBindings["openai:s"])
		})
	}
}

func TestSessionRoutingLegacyOnlyAndManualUnbind(t *testing.T) {
	cache := &schedulerTestGatewayCache{sessionBindings: map[string]int64{"openai:old": 11}}
	svc := &OpenAIGatewayService{cache: cache, settingService: routingSettings("fixed", "legacy", nil)}
	ctx := svc.WithSessionRouting(withOpenAILegacySessionHash(context.Background(), "old"), "gpt")
	require.NoError(t, svc.BindStickySession(ctx, nil, "new", 12))
	require.NotContains(t, cache.sessionBindings, "openai:new")
	require.Equal(t, int64(11), cache.sessionBindings["openai:old"])
	cache.sessionBindings["openai:new"] = -1
	id, err := svc.getStickySessionAccountID(ctx, nil, "new")
	require.ErrorIs(t, err, ErrStickySessionNotFound)
	require.Zero(t, id)
	require.NoError(t, svc.BindStickySession(ctx, nil, "new", 12))
	require.Equal(t, int64(12), cache.sessionBindings["openai:new"])
	require.Equal(t, int64(12), cache.sessionBindings["openai:old"])
}

func TestSessionRoutingConcurrentTerminalWrite(t *testing.T) {
	cache := &schedulerTestGatewayCache{sessionBindings: map[string]int64{"session": 3}}
	gateway := &GatewayService{cache: cache, settingService: routingSettings("always", "legacy", nil)}
	ctx := gateway.WithSessionRouting(context.Background(), "model")
	for _, attempted := range [][]int64{nil, {1}} {
		require.NoError(t, gateway.BindStickySessionUnlessRebound(ctx, nil, "session", 2, attempted))
		require.Equal(t, int64(3), cache.sessionBindings["session"])
	}
	require.NoError(t, gateway.BindStickySessionUnlessRebound(ctx, nil, "session", 2, []int64{1, 3}))
	require.Equal(t, int64(2), cache.sessionBindings["session"])
}

func TestSessionRoutingWSModelChange(t *testing.T) {
	svc := &OpenAIGatewayService{settingService: routingSettings("always", "legacy", map[string]string{"gpt-*": "fixed"})}
	ctx := svc.WithSessionRouting(context.Background(), "first-model")
	require.True(t, sessionRebindAlways(ctx))
	next := svc.WithSessionRoutingForTurn(ctx, "gpt-next")
	require.Equal(t, "fixed", routingFromContext(next).policy)
	require.True(t, sessionRebindAlways(ctx))
}

func routingCodexContext(t *testing.T, svc *OpenAIGatewayService, body string) (context.Context, string) {
	t.Helper()
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	c.Request.Header.Set("session-id", "parent")
	if body == "" {
		c.Request.Header.Set(openAISubagentHeader, "collab_spawn")
		c.Request.Header.Set(codexParentThreadIDHeader, "parent")
		c.Request.Header.Set("thread-id", "child")
	}
	key := svc.GenerateSessionHash(c, []byte(body))
	return svc.WithOpenAISessionRouting(context.Background(), c, []byte(body), "gpt-5", key)
}

func routingOpenAITestService(settings *SettingService, advanced, weighted string, busy bool) (*OpenAIGatewayService, *schedulerTestGatewayCache) {
	accounts := []Account{
		{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true, Concurrency: 1, Priority: 10, GroupIDs: []int64{7}},
		{ID: 2, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true, Concurrency: 1, Priority: 0, GroupIDs: []int64{7}},
	}
	cfg := &config.Config{}
	cfg.Gateway.OpenAIWS.LBTopK = 1
	cfg.Gateway.OpenAIWS.SessionHashDualWriteOld = true
	cfg.Gateway.OpenAIWS.SessionHashReadOldFallback = true
	cache := &schedulerTestGatewayCache{sessionBindings: map[string]int64{"openai:" + DeriveSessionHashFromSeed("parent"): 1}}
	return &OpenAIGatewayService{
		accountRepo: schedulerGroupAwareOpenAIAccountRepo{schedulerTestOpenAIAccountRepo{accounts: accounts}},
		cfg:         cfg, cache: cache, settingService: settings,
		rateLimitService:   newOpenAIAdvancedSchedulerRateLimitService(advanced, weighted),
		concurrencyService: NewConcurrencyService(schedulerTestConcurrencyCache{acquireResults: map[int64]bool{1: !busy, 2: true}}),
	}, cache
}

func TestSessionRoutingSharedGatewayAndKeyIsolation(t *testing.T) {
	for _, tc := range []struct {
		policy string
		denied bool
		want   int64
	}{
		{"fixed", false, 1}, {"hard", false, 1}, {"always", false, 2}, {"always", true, 1},
	} {
		t.Run(tc.policy, func(t *testing.T) {
			cache := &schedulerTestGatewayCache{sessionBindings: map[string]int64{"session": 1}}
			svc := &GatewayService{
				cache: cache, cfg: &config.Config{RunMode: config.RunModeStandard},
				settingService: routingSettings(tc.policy, "legacy", nil),
				accountRepo: schedulerTestOpenAIAccountRepo{accounts: []Account{
					{ID: 1, Platform: PlatformAnthropic, Status: StatusActive, Schedulable: false},
					{ID: 2, Platform: PlatformAnthropic, Status: StatusActive, Schedulable: true},
				}},
			}
			ctx := context.WithValue(context.Background(), ctxkey.ForcePlatform, PlatformAnthropic)
			if tc.denied {
				ctx = WithKeyPolicy(ctx, KeyRoutePolicy{AccountIDs: []int64{2}})
			}
			account, err := svc.SelectAccountForModel(ctx, nil, "session", "claude-3-5-sonnet-20241022")
			require.NoError(t, err)
			require.Equal(t, int64(2), account.ID)
			require.Empty(t, cache.deletedSessions)
			require.Equal(t, tc.want, cache.sessionBindings["session"])
		})
	}
}

func TestSessionRoutingIndependentMissingThreadDoesNotDualWriteParent(t *testing.T) {
	svc, cache := routingOpenAITestService(routingSettings("legacy", "independent", nil), "true", "false", false)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	c.Request.Header.Set("session-id", "parent")
	c.Request.Header.Set(openAISubagentHeader, "worker")
	c.Request.Header.Set(codexParentThreadIDHeader, "parent")
	parent := svc.GenerateSessionHash(c, nil)
	legacy := openAILegacySessionHashFromContext(c.Request.Context())
	cache.sessionBindings["openai:"+legacy] = 1
	ctx, key := svc.WithOpenAISessionRouting(c.Request.Context(), c, nil, "gpt-5", parent)
	require.Empty(t, key)
	require.NoError(t, svc.BindStickySession(ctx, nil, "pool-mode-retry-key", 2))
	require.Equal(t, int64(1), cache.sessionBindings["openai:"+legacy])
}

func TestSessionRoutingParentAcrossSchedulers(t *testing.T) {
	const wsFrame = `{"type":"response.create","response":{"model":"gpt-5","client_metadata":{"x-codex-turn-metadata":"{\"parent_thread_id\":\"parent\",\"thread_id\":\"child\",\"subagent_kind\":\"collab_spawn\"}"}}}`
	gid := int64(7)
	for _, mode := range []struct{ name, advanced, weighted string }{
		{"legacy", "false", "false"}, {"advanced", "true", "false"}, {"weighted", "true", "true"},
	} {
		for _, tc := range []struct {
			name, body string
			want       int64
		}{
			{"http", "", 1}, {"ws", wsFrame, 1}, {"busy", wsFrame, 2}, {"denied", "", 2},
			{"excluded", "", 2}, {"moved", "", 2}, {"independent", wsFrame, 2},
		} {
			t.Run(mode.name+"/"+tc.name, func(t *testing.T) {
				affinity := "parent"
				if tc.name == "independent" {
					affinity = "independent"
				}
				svc, cache := routingOpenAITestService(routingSettings("always", affinity, nil), mode.advanced, mode.weighted, tc.name == "busy")
				ctx, key := routingCodexContext(t, svc, tc.body)
				excluded := make(map[int64]struct{})
				parent, old := deriveOpenAISessionHashes("parent")
				cache.sessionBindings["openai:"+old] = 1
				switch tc.name {
				case "denied":
					ctx = WithKeyPolicy(ctx, KeyRoutePolicy{AccountIDs: []int64{2}})
				case "excluded":
					excluded[1] = struct{}{}
				case "moved":
					svc.accountRepo.(schedulerGroupAwareOpenAIAccountRepo).accounts[0].GroupIDs = []int64{8}
				case "independent":
					require.NotEmpty(t, key)
					require.NotEqual(t, parent, key)
					require.NotEqual(t, old, openAILegacySessionHashFromContext(ctx))
					cache.sessionBindings["openai:"+key] = 2
				}
				sel, decision, err := svc.SelectAccountWithScheduler(ctx, &gid, "", key, "gpt-5", excluded, OpenAIUpstreamTransportAny, false)
				require.NoError(t, err)
				require.NotNil(t, sel)
				if sel.ReleaseFunc != nil {
					defer sel.ReleaseFunc()
				}
				require.True(t, sel.Acquired)
				require.Equal(t, tc.want, sel.Account.ID)
				require.Equal(t, tc.want == 1, decision.Layer == openAIAccountScheduleLayerSubagentParent)
				require.NoError(t, svc.BindRoutedSessionAfterAdmission(ctx, &gid, key, sel))
				if affinity == "parent" {
					require.NoError(t, svc.BindRoutedSessionAfterAdmission(ctx, &gid, parent, sel))
					require.Len(t, cache.sessionBindings, 2)
				} else {
					require.Equal(t, int64(2), cache.sessionBindings["openai:"+key])
				}
				require.Equal(t, int64(1), cache.sessionBindings["openai:"+parent])
				require.Equal(t, int64(1), cache.sessionBindings["openai:"+old])
				require.Empty(t, cache.deletedSessions)
				if tc.name == "busy" {
					require.Empty(t, excluded)
				}
			})
		}
	}
}

func TestSessionRoutingRebindAfterAdmission(t *testing.T) {
	gid := int64(7)
	key := DeriveSessionHashFromSeed("parent")
	for _, advanced := range []string{"false", "true"} {
		for _, tc := range []struct {
			policy string
			status int
			want   int64
		}{
			{"hard", 401, 2}, {"hard", 503, 1}, {"fixed", 401, 1}, {"always", 503, 2},
		} {
			t.Run(advanced+"/"+tc.policy+"/"+http.StatusText(tc.status), func(t *testing.T) {
				svc, cache := routingOpenAITestService(routingSettings("legacy", "legacy", map[string]string{"public-*": tc.policy}), advanced, "false", false)
				ctx := svc.WithSessionRouting(context.Background(), "public-model")
				RecordSessionRoutingFailure(ctx, 1, &UpstreamFailoverError{StatusCode: tc.status})
				sel, _, err := svc.SelectAccountWithScheduler(ctx, &gid, "", key, "gpt-5", map[int64]struct{}{1: {}}, OpenAIUpstreamTransportAny, false)
				require.NoError(t, err)
				require.NotNil(t, sel)
				if sel.ReleaseFunc != nil {
					defer sel.ReleaseFunc()
				}
				require.Equal(t, int64(2), sel.Account.ID)
				require.Equal(t, int64(1), cache.sessionBindings["openai:"+key], "pre-admission must leave the original intact")
				require.NoError(t, svc.BindRoutedSessionAfterAdmission(ctx, &gid, key, sel))
				require.Equal(t, tc.want, cache.sessionBindings["openai:"+key])
			})
		}
	}
}

func TestSessionRoutingAmbiguousAndReviewLineage(t *testing.T) {
	for _, mode := range []string{"legacy", "parent", "independent"} {
		t.Run(mode, func(t *testing.T) {
			svc := &OpenAIGatewayService{settingService: routingSettings("legacy", mode, nil)}
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			c.Request.Header.Set(openAISubagentHeader, "review")
			c.Request.Header.Set(codexParentThreadIDHeader, "parent")
			ctx, _ := svc.WithOpenAISessionRouting(context.Background(), c, nil, codexAutoReviewModel, "child")
			hint, ok := openAIGuardianParentAffinityFromContext(ctx)
			require.True(t, ok)
			require.False(t, hint.ordinary)
			c.Request.Header.Set(openAISubagentHeader, "worker")
			c.Request.Header.Set(codexTurnMetadataHeader, `{"parent_thread_id":"someone-else","subagent_kind":"worker"}`)
			ctx, _ = svc.WithOpenAISessionRouting(context.Background(), c, nil, "gpt-5", "child")
			_, ok = openAIGuardianParentAffinityFromContext(ctx)
			require.False(t, ok)
			c.Request.Header.Set(codexTurnMetadataHeader, `{"parent_thread_id":"parent","subagent_kind":"review"}`)
			ctx, _ = svc.WithOpenAISessionRouting(context.Background(), c, nil, "gpt-5", "child")
			_, ok = openAIGuardianParentAffinityFromContext(ctx)
			require.False(t, ok)
		})
	}
}
