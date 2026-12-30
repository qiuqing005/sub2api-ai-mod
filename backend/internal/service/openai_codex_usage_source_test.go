//go:build unit

package service

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestGetOpenAIUsage_RepeatClickWaitsForWarmCacheRefresh(t *testing.T) {
	account := &Account{ID: 9708, Platform: PlatformOpenAI, Type: AccountTypeOAuth,
		Credentials: map[string]any{"access_token": "local-token", "chatgpt_account_id": "quota-repeat"}}
	repo := &sparkShadowUsageTestRepo{accounts: map[int64]*Account{account.ID: account}}
	started, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch calls.Add(1) {
		case 1:
			_, _ = w.Write([]byte(`{"rate_limit":{"primary_window":{"used_percent":12,"limit_window_seconds":18000,"reset_after_seconds":3600}}}`))
		case 2:
			close(started)
			<-release
			_, _ = w.Write([]byte(`{"rate_limit":{"primary_window":{"used_percent":89,"limit_window_seconds":18000,"reset_after_seconds":3600}}}`))
		default:
			http.Error(w, "duplicate upstream request", http.StatusTooManyRequests)
		}
	}))
	defer server.Close()
	defer unblock()
	svc := &AccountUsageService{cache: NewUsageCache(), accountRepo: repo,
		openAIQuotaService: NewOpenAIQuotaService(repo, nil, NewOpenAITokenProvider(repo, nil, nil), newQuotaRedirectingFactory(server), nil)}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	warm, err := svc.getOpenAIUsage(ctx, account, false)
	require.NoError(t, err)
	require.NotNil(t, warm.FiveHour)
	require.Equal(t, 12., warm.FiveHour.Utilization)
	results := make(chan *UsageInfo, 2)
	click := func() {
		usage, err := svc.getOpenAIUsage(ctx, account, true)
		if err != nil {
			t.Error(err)
		}
		results <- usage
	}
	go click()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("manual refresh did not reach upstream")
	}
	go click()
	select {
	case <-results:
		t.Fatal("a repeat click returned stale data while the refresh was in flight")
	case <-time.After(60 * time.Millisecond):
	}
	unblock()
	var refreshedAt time.Time
	for range 2 {
		got := <-results
		require.NotNil(t, got)
		require.Empty(t, got.ErrorCode)
		require.NotNil(t, got.FiveHour)
		require.Equal(t, 89., got.FiveHour.Utilization)
		require.NotNil(t, got.UpdatedAt)
		refreshedAt = *got.UpdatedAt
	}
	beforeWrite := *account
	beforeWrite.Extra = map[string]any{"codex_5h_used_percent": 12., "codex_usage_updated_at": refreshedAt.Format(time.RFC3339)}
	cached, err := svc.getOpenAIUsage(ctx, &beforeWrite, true)
	require.NoError(t, err)
	require.Equal(t, 89., cached.FiveHour.Utilization)
	require.EqualValues(t, 2, calls.Load())
}

func TestGetOpenAIUsage_OrdinaryOAuthUsesQuotaEndpoint(t *testing.T) {
	window := &OpenAIQuotaUsage{RateLimit: &OpenAIRateLimit{
		PrimaryWindow:   &OpenAIRateLimitWindow{UsedPercent: 42, LimitWindowSeconds: 18000, ResetAfterSeconds: 3600},
		SecondaryWindow: &OpenAIRateLimitWindow{UsedPercent: 10, LimitWindowSeconds: 604800, ResetAfterSeconds: 86400},
	}}
	account := &Account{
		ID: 701, Platform: PlatformOpenAI, Type: AccountTypeOAuth,
		Credentials: map[string]any{"chatgpt_account_id": "test-quota-account"},
		Extra:       buildCodexPrimaryWindowExtraUpdates(window, time.Now().Add(-time.Hour)),
	}
	require.False(t, account.IsOpenAIResponsesWebSocketV2Enabled())
	account.Extra["codex_5h_used_percent"] = float64(1)
	account.Extra["codex_7d_used_percent"] = float64(2)
	updates := make(chan map[string]any, 2)
	repo := &sparkShadowUsageTestRepo{
		accounts: map[int64]*Account{account.ID: account}, updateExtraCh: updates,
	}
	tokens := &stubQuotaTokenCache{tokens: map[string]string{OpenAITokenCacheKey(account): "test-quota-token"}}
	var usageCalls atomic.Int32
	var failUsage atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("quota refresh must never send inference/consume requests: %s %s", r.Method, r.URL.Path)
			http.Error(w, "unexpected write", http.StatusBadRequest)
			return
		}
		if r.Header.Get("authorization") != "Bearer test-quota-token" || r.Header.Get("chatgpt-account-id") != "test-quota-account" {
			t.Error("quota request did not use the ordinary account credentials")
		}
		w.Header().Set("content-type", "application/json")
		switch r.URL.Path {
		case "/backend-api/wham/usage":
			usageCalls.Add(1)
			if failUsage.Load() {
				http.Error(w, "test quota failure", http.StatusServiceUnavailable)
				return
			}
			if err := json.NewEncoder(w).Encode(window); err != nil {
				t.Error(err)
			}
		case "/backend-api/wham/rate-limit-reset-credits":
			// QueryUsage also reads credit details; it must not consume a credit.
			_, _ = w.Write([]byte(`{"available_count":0,"credits":[]}`))
		default:
			t.Errorf("unexpected quota refresh endpoint: %s", r.URL.Path)
			http.Error(w, "unexpected endpoint", http.StatusBadRequest)
		}
	}))
	defer server.Close()
	svc := &AccountUsageService{
		accountRepo: repo,
		openAIQuotaService: NewOpenAIQuotaService(repo, nil, NewOpenAITokenProvider(repo, tokens, nil),
			newQuotaRedirectingFactory(server), nil),
		cache: &UsageCache{},
	}
	waitForPersistence := func() {
		t.Helper()
		select {
		case extra := <-updates:
			require.Equal(t, float64(42), extra["codex_5h_used_percent"])
			require.Equal(t, float64(10), extra["codex_7d_used_percent"])
		case <-time.After(2 * time.Second):
			t.Fatal("quota refresh did not persist the ordinary account windows")
		}
	}
	usage, err := svc.getOpenAIUsage(context.Background(), account, false)
	require.NoError(t, err)
	require.NotNil(t, usage.FiveHour)
	require.NotNil(t, usage.SevenDay)
	require.Equal(t, float64(42), usage.FiveHour.Utilization)
	require.Equal(t, int32(1), usageCalls.Load())
	waitForPersistence()

	_, err = svc.getOpenAIUsage(context.Background(), account, false)
	require.NoError(t, err)
	require.Equal(t, int32(1), usageCalls.Load(), "fresh snapshots must not issue another request")
	_, err = svc.getOpenAIUsage(context.Background(), account, true)
	require.NoError(t, err)
	require.Equal(t, int32(2), usageCalls.Load(), "explicit force must bypass the deadline")
	waitForPersistence()

	failUsage.Store(true)
	// The list may still have a complete pre-click row while the async
	// persistence is pending. It is not stale by the normal ten minute rule.
	old := *account
	old.Extra = buildCodexPrimaryWindowExtraUpdates(window, time.Now().Add(-time.Minute))
	old.Extra["codex_5h_used_percent"] = 2.
	cached, err := svc.getOpenAIUsage(context.Background(), &old, true)
	require.NoError(t, err)
	require.Equal(t, "passive", cached.Source)
	require.Equal(t, float64(42), cached.FiveHour.Utilization)
	require.Equal(t, int32(2), usageCalls.Load(), "repeat clicks reuse the successful forced probe")
	waitForPersistence()
	newer := *account
	newer.Extra = buildCodexPrimaryWindowExtraUpdates(window, time.Now().Add(time.Second))
	newer.Extra["codex_5h_used_percent"] = 51.
	cached, err = svc.getOpenAIUsage(context.Background(), &newer, true)
	require.NoError(t, err)
	require.Equal(t, 51., cached.FiveHour.Utilization, "cached data must not overwrite newer headers")
	svc.cache.openAIForceProbeCache.Store(account.ID, time.Now().Add(-openAIForceProbeCooldown))
	failed, err := svc.getOpenAIUsage(context.Background(), account, true)
	require.NoError(t, err)
	require.Equal(t, errorCodeQuotaRefreshFailed, failed.ErrorCode)
	require.Equal(t, int32(3), usageCalls.Load(), "quota failure must not fall back to inference")
	failUsage.Store(false)
	retry, err := svc.getOpenAIUsage(context.Background(), account, true)
	require.NoError(t, err)
	require.Equal(t, "active", retry.Source)
	require.Equal(t, int32(4), usageCalls.Load(), "failed refresh must not block the next click")
}

func TestOpenAIQuotaResetDiscardsInFlightSnapshot(t *testing.T) {
	account := &Account{ID: 9707, Platform: PlatformOpenAI, Type: AccountTypeOAuth,
		Credentials: map[string]any{"access_token": "local-token", "chatgpt_account_id": "test-reset"}}
	repo := &sparkShadowUsageTestRepo{accounts: map[int64]*Account{account.ID: account}}
	var calls atomic.Int32
	started, release := make(chan struct{}), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/backend-api/wham/usage":
			if calls.Add(1) == 1 {
				close(started)
				<-release
				_, _ = w.Write([]byte(`{"rate_limit":{"primary_window":{"used_percent":98}}}`))
				return
			}
			_, _ = w.Write([]byte(`{"rate_limit":{"primary_window":{"used_percent":2}}}`))
		case manualResetCreditsPath:
			_, _ = w.Write([]byte(`{"credits":[]}`))
		case manualResetConsumePath:
			_, _ = w.Write([]byte(`{"code":"ok","windows_reset":1}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	quota := NewOpenAIQuotaService(repo, nil, NewOpenAITokenProvider(repo, nil, nil), newQuotaRedirectingFactory(server), nil)
	first := make(chan error, 1)
	go func() { _, err := quota.QueryUsageOnly(t.Context(), account.ID, false); first <- err }()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("first request did not start")
	}
	_, err := quota.ResetCredit(t.Context(), account.ID)
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	after, err := quota.QueryUsageOnly(ctx, account.ID, false)
	require.NoError(t, err)
	require.Equal(t, 2., after.RateLimit.PrimaryWindow.UsedPercent)
	close(release)
	require.Error(t, <-first)
	cached, err := quota.QueryUsageOnly(t.Context(), account.ID, false)
	require.NoError(t, err)
	require.Equal(t, 2., cached.RateLimit.PrimaryWindow.UsedPercent)
	require.EqualValues(t, 2, calls.Load())
}

// 额度改从 /wham/usage 取（真实 Codex 客户端读的就是这个接口），不再向 /responses
// 发合成推理请求蹭响应头。这里钉住顶层 rate_limit 能映射出与旧路径同名的 extra 键。
func TestBuildCodexPrimaryWindowExtraUpdates(t *testing.T) {
	now := time.Date(2026, 9, 9, 12, 0, 0, 0, time.UTC)
	usage := &OpenAIQuotaUsage{
		RateLimit: &OpenAIRateLimit{
			PrimaryWindow:   &OpenAIRateLimitWindow{UsedPercent: 12, LimitWindowSeconds: 5 * 3600, ResetAfterSeconds: 900},
			SecondaryWindow: &OpenAIRateLimitWindow{UsedPercent: 34, LimitWindowSeconds: 7 * 24 * 3600, ResetAfterSeconds: 86400},
		},
	}
	updates := buildCodexPrimaryWindowExtraUpdates(usage, now)
	require.Equal(t, float64(12), updates["codex_5h_used_percent"])
	require.Equal(t, 900, updates["codex_5h_reset_after_seconds"])
	require.Equal(t, 300, updates["codex_5h_window_minutes"])
	require.Equal(t, float64(34), updates["codex_7d_used_percent"])
	require.Equal(t, 86400, updates["codex_7d_reset_after_seconds"])
	require.Equal(t, now.Add(900*time.Second).Format(time.RFC3339), updates["codex_5h_reset_at"])
	require.NotEmpty(t, updates["codex_usage_updated_at"])

	// 顶层没有 rate_limit 时不写任何键，交给调用方保持上一次的快照。
	require.Nil(t, buildCodexPrimaryWindowExtraUpdates(&OpenAIQuotaUsage{}, now))
	require.Nil(t, buildCodexPrimaryWindowExtraUpdates(nil, now))
}

// 固定 10 分钟的刷新节奏本身就是可识别的自动化特征，改成 [10,30] 分钟随机。
func TestNextOpenAIProbeAllowedAtJitters(t *testing.T) {
	now := time.Date(2026, 9, 9, 12, 0, 0, 0, time.UTC)
	seen := map[time.Duration]struct{}{}
	for i := 0; i < 200; i++ {
		d := nextOpenAIProbeAllowedAt(now).Sub(now)
		require.GreaterOrEqual(t, d, openAIProbeCacheTTL, "不得早于最小间隔")
		require.LessOrEqual(t, d, openAIProbeCacheTTLMax, "不得超过最大间隔")
		seen[d] = struct{}{}
	}
	require.Greater(t, len(seen), 1, "必须有抖动，否则和固定间隔没区别")
}

func TestOpenAIQuotaCacheHonoursStoredDeadline(t *testing.T) {
	now := time.Date(2026, 9, 9, 12, 0, 0, 0, time.UTC)
	var cached *openAIQuotaCachedUsage
	require.False(t, cached.fresh(now))
	cached = &openAIQuotaCachedUsage{nextAllowedAt: nextOpenAIProbeAllowedAt(now)}
	require.True(t, cached.fresh(now.Add(openAIProbeCacheTTL-time.Second)))
	require.False(t, cached.fresh(now.Add(openAIProbeCacheTTLMax+time.Second)))
	require.False(t, cached.fresh(cached.nextAllowedAt), "到期边界必须允许刷新")
}
