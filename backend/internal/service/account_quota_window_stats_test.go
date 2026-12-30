package service

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/antigravity"
	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
	"github.com/stretchr/testify/require"
)

type quotaStatsStub struct {
	UsageLogRepository
	ids     []int64
	windows []QuotaStatsWindow
	result  map[string]*WindowStats
	err     error
	calls   int
}

type slowCodexStats struct {
	UsageLogRepository
	canceled chan struct{}
}

type sharedCodexStats struct {
	UsageLogRepository
	calls            atomic.Int32
	started, release chan struct{}
}

func (r *sharedCodexStats) GetQuotaWindowStats(ctx context.Context, _ []int64, _ []QuotaStatsWindow) (map[string]*WindowStats, error) {
	if r.calls.Add(1) == 1 {
		close(r.started)
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-r.release:
		return map[string]*WindowStats{"live_5h": {Cost: 9}}, nil
	}
}

func TestCodexWindowStatsCallerCancellationDoesNotCancelSharedSQL(t *testing.T) {
	repo := &sharedCodexStats{started: make(chan struct{}), release: make(chan struct{})}
	svc := &AccountUsageService{usageLogRepo: repo, cache: NewUsageCache()}
	now := time.Now()
	windows := []QuotaStatsWindow{{Key: "live_5h", StartAt: now.Add(-time.Hour), EndAt: now}}
	load := func(ctx context.Context) map[string]*WindowStats {
		return svc.cachedQuotaWindowStats(ctx, 17, []int64{17}, windows, windows, codexWindowStatsTimeout)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan map[string]*WindowStats, 1)
	go func() { done <- load(ctx) }()
	select {
	case <-repo.started:
	case <-time.After(time.Second):
		t.Fatal("SQL did not start")
	}
	cancel()
	require.Nil(t, <-done)
	close(repo.release)
	stats := load(t.Context())
	require.NotNil(t, stats["live_5h"])
	require.Equal(t, 9., stats["live_5h"].Cost)
	require.EqualValues(t, 1, repo.calls.Load())
}

func (r *slowCodexStats) GetQuotaWindowStats(ctx context.Context, _ []int64, _ []QuotaStatsWindow) (map[string]*WindowStats, error) {
	<-ctx.Done()
	close(r.canceled)
	return nil, ctx.Err()
}

func TestCodexQuotaSurvivesSlowLocalStats(t *testing.T) {
	at := time.Now().UTC().Truncate(time.Second)
	account := &Account{ID: 7014, Platform: PlatformOpenAI, Type: AccountTypeOAuth,
		Extra: map[string]any{"codex_usage_updated_at": at.Format(time.RFC3339), "codex_5h_used_percent": 24.0, "codex_7d_used_percent": 38.0}}
	repo := &slowCodexStats{canceled: make(chan struct{})}
	svc := &AccountUsageService{usageLogRepo: repo, cache: NewUsageCache()}
	started := time.Now()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	got, err := svc.getOpenAIUsage(ctx, account, false)
	require.NoError(t, err)
	require.Less(t, time.Since(started), codexWindowStatsTimeout+time.Second)
	select {
	case <-repo.canceled:
	case <-time.After(time.Second):
		t.Fatal("slow SQL was not canceled")
	}
	require.Empty(t, got.ErrorCode)
	require.True(t, got.WindowStatsUnavailable)
	require.Equal(t, 24.0, got.FiveHour.Utilization)
	require.Equal(t, 38.0, got.SevenDay.Utilization)
	require.True(t, got.UpdatedAt.Equal(at))
	require.Nil(t, got.SevenDay.WindowStats)
	require.Empty(t, got.QuotaAnomalies)
}

func TestCodexBatchStatsPreserveObservationBoundary(t *testing.T) {
	at := time.Now().UTC().Add(-time.Minute).Truncate(time.Second)
	account := &Account{ID: 7015, Platform: PlatformOpenAI, Type: AccountTypeOAuth,
		Credentials: map[string]any{"plan_type": "plus"},
		Extra: map[string]any{
			"codex_usage_updated_at": at.Format(time.RFC3339),
			"codex_5h_used_percent":  24.0, "codex_5h_reset_at": at.Add(time.Hour).Format(time.RFC3339),
			"codex_7d_used_percent": 38.0, "codex_7d_reset_at": at.Add(24 * time.Hour).Format(time.RFC3339),
		}}
	cleanupQuotaObservation(t, account.ID)
	repo := &quotaStatsStub{result: map[string]*WindowStats{
		"live_5h": {Cost: 12}, "live_7d": {Cost: 99}, "5h": {Cost: 5}, "7d": {Cost: 89},
	}}
	svc := &AccountUsageService{usageLogRepo: repo, cache: NewUsageCache()}
	before := time.Now()
	got, err := svc.getOpenAIUsage(t.Context(), account, false)
	require.NoError(t, err)
	require.False(t, got.WindowStatsUnavailable)
	require.Equal(t, 12.0, got.FiveHour.WindowStats.Cost)
	require.Equal(t, 99.0, got.SevenDay.WindowStats.Cost)
	require.Len(t, got.QuotaAnomalies, 2)
	require.Equal(t, 1, repo.calls)
	require.Len(t, repo.windows, 4)
	for _, w := range repo.windows {
		switch w.Key {
		case "5h", "7d":
			require.True(t, w.EndAt.Equal(at))
		case "live_5h", "live_7d":
			require.False(t, w.EndAt.Before(before))
		default:
			t.Fatalf("unexpected window %q", w.Key)
		}
	}
}

func (r *quotaStatsStub) GetQuotaWindowStats(_ context.Context, ids []int64, windows []QuotaStatsWindow) (map[string]*WindowStats, error) {
	r.calls++
	r.ids, r.windows = ids, windows
	return r.result, r.err
}

type quotaAccountStub struct {
	AccountRepository
	extra   map[string]any
	updates int
}

func (r *quotaAccountStub) UpdateExtra(_ context.Context, _ int64, values map[string]any) error {
	r.updates++
	for key, value := range values {
		r.extra[key] = value
	}
	return nil
}

func TestAnthropicQuotaWindowStatsUseExistingSpendAndSamplingCutoff(t *testing.T) {
	now := time.Now().UTC()
	sampled, reset5h, reset7d := now.Add(-2*time.Minute), now.Add(time.Hour), now.Add(48*time.Hour)
	stats := &quotaStatsStub{result: map[string]*WindowStats{"5h": {Cost: 10}, "7d": {Cost: 150}, "sonnet": {Cost: 30}}}
	svc := &AccountUsageService{usageLogRepo: stats, cache: NewUsageCache()}
	usage := &UsageInfo{UpdatedAt: &sampled, FiveHour: &UsageProgress{Utilization: 20, ResetsAt: &reset5h}, SevenDay: &UsageProgress{Utilization: 30, ResetsAt: &reset7d}, SevenDaySonnet: &UsageProgress{Utilization: 10, ResetsAt: &reset7d}}
	svc.addAnthropicQuotaWindowStats(context.Background(), &Account{ID: 7}, usage)
	require.Equal(t, 1, stats.calls)
	require.Len(t, stats.windows, 3)
	require.Equal(t, reset5h.Add(-5*time.Hour), stats.windows[0].StartAt)
	require.Equal(t, reset7d.Add(-7*24*time.Hour), stats.windows[1].StartAt)
	require.Equal(t, "claude-sonnet-", stats.windows[2].ModelPrefix)
	for _, window := range stats.windows {
		require.Equal(t, sampled, window.EndAt)
	}
	require.Equal(t, 10.0, usage.FiveHour.WindowStats.Cost)
	require.Equal(t, 150.0, usage.SevenDay.WindowStats.Cost)
	svc.addAnthropicQuotaWindowStats(context.Background(), &Account{ID: 7}, usage)
	require.Equal(t, 1, stats.calls)
	raw, err := json.Marshal(usage)
	require.NoError(t, err)
	require.NotContains(t, string(raw), `"estimate"`, "no duplicate estimator in the wire contract")
}

func TestQuotaWindowStatsRejectExpiredSamplesAndDatabaseErrors(t *testing.T) {
	now := time.Now().UTC()
	reset, sampled := now.Add(-time.Hour), now.Add(-2*time.Hour)
	stats := &quotaStatsStub{err: errors.New("db unavailable")}
	svc := &AccountUsageService{usageLogRepo: stats, cache: NewUsageCache()}
	usage := &UsageInfo{UpdatedAt: &sampled, SevenDay: &UsageProgress{Utilization: 50, ResetsAt: &reset, WindowStats: &WindowStats{Cost: 999}}}
	svc.addAnthropicQuotaWindowStats(context.Background(), &Account{ID: 7}, usage)
	require.Zero(t, stats.calls)
	require.Nil(t, usage.SevenDay.WindowStats)
	reset = now.Add(time.Hour)
	svc.addAnthropicQuotaWindowStats(context.Background(), &Account{ID: 7}, usage)
	require.Equal(t, 1, stats.calls)
	require.Nil(t, usage.SevenDay.WindowStats)
}

func TestAntigravitySummaryGroupsUseExplicitMembershipNotModelPercentages(t *testing.T) {
	var summary antigravity.QuotaSummaryResponse
	require.NoError(t, json.Unmarshal([]byte(`{"groups":[
	 {"displayName":"Gemini Models","description":"Models within this group: Gemini 3.8 Flash","buckets":[{"bucketId":"gem-week","window":"weekly","remainingFraction":0.5},{"bucketId":"gem-5h","window":"5h","remainingFraction":0.8}]},
	 {"displayName":"Claude and GPT models","description":"Models within this group: Claude Opus 5.5","buckets":[{"bucketId":"claude-week","window":"weekly","remainingFraction":0.5}]},
	 {"displayName":"New model pool","buckets":[{"window":"weekly"}]}
	]}`), &summary))
	catalog := &antigravity.FetchAvailableModelsResponse{Models: map[string]antigravity.ModelInfo{
		"chat_20706": {DisplayName: "Gemini 3.8 Flash"}, "gemini-3.8-flash": {DisplayName: "Gemini 3.8 Flash"},
		"claude-opus-5-5": {DisplayName: "Claude Opus 5.5"}, "unrelated": {DisplayName: "Different model"},
	}, DeprecatedModelIDs: map[string]antigravity.DeprecatedModelInfo{"gemini-3-flash": {NewModelID: "gemini-3.8-flash"}}}
	groups := buildAntigravityQuotaGroups(&summary, catalog)
	require.Len(t, groups, 2)
	require.Equal(t, []string{"chat_20706", "gemini-3-flash", "gemini-3.8-flash"}, groups[0].Models)
	require.Equal(t, []string{"claude-opus-5-5"}, groups[1].Models)
	require.Equal(t, "5h", groups[0].Buckets[0].Window)
	require.InDelta(t, 20, groups[0].Buckets[0].Utilization, 0.001)
	require.Equal(t, 50.0, groups[1].Buckets[0].Utilization)

	// New entitlement is one additional upstream group, not new catalog rows.
	summary.Groups[2].Buckets[0].Unknown = false
	summary.Groups[2].Buckets[0].RemainingFraction = 0.9
	require.Len(t, buildAntigravityQuotaGroups(&summary, catalog), 3)
}

func TestAntigravitySummaryDoesNotInventMembership(t *testing.T) {
	catalog := &antigravity.FetchAvailableModelsResponse{Models: map[string]antigravity.ModelInfo{"m": {DisplayName: "Gemini New"}}}
	for _, description := range []string{"", "Shared pool", "Models within this group: Missing", "Models within this group: Gemini New, Missing"} {
		require.Empty(t, antigravityQuotaGroupModels(description, catalog))
	}
	summary := &antigravity.QuotaSummaryResponse{Groups: []antigravity.QuotaSummaryGroup{
		{Description: "Models within this group: Gemini New", Buckets: []antigravity.QuotaSummaryBucket{{RemainingFraction: 0.5}}},
		{Description: "Models within this group: Gemini New", Buckets: []antigravity.QuotaSummaryBucket{{RemainingFraction: 0.5}}},
	}}
	groups := buildAntigravityQuotaGroups(summary, catalog)
	for _, group := range groups {
		require.Empty(t, group.Models)
	}
}

func TestAntigravityQuotaWindowStatsAggregatePoolOnce(t *testing.T) {
	now, reset := time.Now().UTC(), time.Now().UTC().Add(time.Hour)
	usage := &UsageInfo{UpdatedAt: &now, AntigravityQuotaGroups: []*AntigravityQuotaGroup{{ID: "gemini", Models: []string{"gemini-flash", "gemini-pro"}, Buckets: []*AntigravityQuotaBucket{{ID: "weekly", Window: "weekly", UsageProgress: UsageProgress{Utilization: 20, ResetsAt: &reset}}}}}}
	stats := &quotaStatsStub{result: map[string]*WindowStats{"gemini:weekly": {Cost: 100}}}
	account := &Account{ID: 7, Extra: map[string]any{}}
	repo := &quotaAccountStub{extra: account.Extra}
	svc := &AccountUsageService{usageLogRepo: stats, accountRepo: repo, cache: NewUsageCache()}
	svc.addAntigravityQuotaWindowStats(context.Background(), account, usage)
	require.Len(t, stats.windows, 1)
	require.Equal(t, []string{"gemini-flash", "gemini-pro"}, stats.windows[0].Models)
	require.Equal(t, reset.Add(-7*24*time.Hour), stats.windows[0].StartAt)
	require.Equal(t, now, stats.windows[0].EndAt)
	require.Equal(t, 100.0, usage.AntigravityQuotaGroups[0].Buckets[0].WindowStats.Cost)
	require.Zero(t, repo.updates, "no persistent calibration or relearning")
}

func TestGrokQuotaWindowStatsKeepOfficialDollarBalanceSeparate(t *testing.T) {
	now := time.Now().UTC()
	start, end, sample := now.Add(-24*time.Hour), now.Add(24*time.Hour), now.Add(-time.Minute)
	limit, used := 150.0, 45.0
	stats := &quotaStatsStub{result: map[string]*WindowStats{"weekly": {Cost: 20}, "monthly": {Cost: 999}}}
	svc := &AccountUsageService{usageLogRepo: stats, cache: NewUsageCache()}
	usage := &UsageInfo{SevenDay: &UsageProgress{Utilization: 10, ResetsAt: &end}, ThirtyDay: &UsageProgress{Utilization: 30, ResetsAt: &end}, GrokBilling: &xai.BillingSummary{
		PeriodType: "weekly", PeriodStart: start.Format(time.RFC3339), PeriodEnd: end.Format(time.RFC3339), WeeklyUpdatedAt: sample.Format(time.RFC3339),
		BillingPeriodStart: start.Format(time.RFC3339), BillingPeriodEnd: end.Format(time.RFC3339), MonthlyUpdatedAt: sample.Format(time.RFC3339), MonthlyLimit: &limit, MonthlyUsed: &used,
	}}
	svc.addGrokQuotaWindowStats(context.Background(), &Account{ID: 5}, usage)
	require.Equal(t, 20.0, usage.SevenDay.WindowStats.Cost)
	require.Equal(t, 999.0, usage.ThirtyDay.WindowStats.Cost)
	require.Equal(t, 150.0, *usage.GrokBilling.MonthlyLimit)
}

func TestAntigravityQuotaKeepsFractionalUsageAndCatalogWithoutQuota(t *testing.T) {
	var models antigravity.FetchAvailableModelsResponse
	require.NoError(t, json.Unmarshal([]byte(`{"models":{"gemini-3.8-flash":{"quotaInfo":{"remainingFraction":0.998}},"unknown":{"quotaInfo":{}},"catalog-only":{"displayName":"Catalog Model"},"invalid":{"quotaInfo":{"remainingFraction":2}}}}`), &models))
	usage := (&AntigravityQuotaFetcher{}).buildUsageInfo(&models, "", "", nil)
	require.Len(t, usage.AntigravityQuota, 1)
	require.InDelta(t, 0.2, usage.AntigravityQuota["gemini-3.8-flash"].Utilization, 1e-8)
	require.Len(t, usage.AntigravityQuotaDetails, 4)
}

func TestQuotaStatsWindowBounds(t *testing.T) {
	now := time.Now()
	require.True(t, ValidQuotaStatsWindows([]QuotaStatsWindow{{Key: "5h", StartAt: now.Add(-time.Hour), EndAt: now}}))
	require.False(t, ValidQuotaStatsWindows([]QuotaStatsWindow{{Key: "5h", StartAt: now.Add(-36 * 24 * time.Hour), EndAt: now}}))
	require.False(t, ValidQuotaStatsWindows(nil))
}

func TestOpenCodeQuotaWindowStatsIncludeSharedKeyAccountsAndExistingLogs(t *testing.T) {
	now := time.Now().UTC()
	sampled := now.Add(-time.Minute)
	rolling, weekly, monthly := now.Add(time.Hour), now.Add(24*time.Hour), now.Add(20*24*time.Hour)
	makeAccount := func(id int64, platform, key string) *Account {
		return &Account{ID: id, Platform: platform, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": key, "base_url": "https://opencode.ai/zen/go/v1"}, Extra: map[string]any{}}
	}
	anchor, sibling, unrelated := makeAccount(7, PlatformOpenAI, "fixture-key"), makeAccount(8, PlatformAnthropic, "fixture-key"), makeAccount(9, PlatformOpenAI, "different-key")
	sibling.Extra[OpenCodeGoUsageSnapshotExtraKey] = &OpenCodeGoUsageSnapshot{Status: "ok", FetchedAt: &sampled, LastAttemptAt: sampled, Data: &OpenCodeGoUsageData{
		Rolling: OpenCodeGoUsageWindow{Percent: 20, ResetsAt: rolling}, Weekly: OpenCodeGoUsageWindow{Percent: 40, ResetsAt: weekly}, Monthly: OpenCodeGoUsageWindow{Percent: 50, ResetsAt: monthly},
	}}
	repo := &openCodeGoUsageTestRepo{accounts: map[int64]*Account{7: anchor, 8: sibling, 9: unrelated}}
	stats := &quotaStatsStub{result: map[string]*WindowStats{"rolling": {Cost: 10}, "weekly": {Cost: 80}}}
	svc := &AccountUsageService{accountRepo: repo, usageLogRepo: stats, cache: NewUsageCache()}
	usage, err := svc.getOpenCodeQuotaUsage(context.Background(), anchor)
	require.NoError(t, err)
	require.Equal(t, []int64{7, 8}, stats.ids)
	require.Equal(t, 10.0, usage.OpenCodeGoUsage.Rolling.WindowStats.Cost)
	require.Equal(t, 80.0, usage.OpenCodeGoUsage.Weekly.WindowStats.Cost)
	require.Nil(t, usage.OpenCodeGoUsage.Monthly.WindowStats)
	require.Equal(t, weekly.Add(-7*24*time.Hour), stats.windows[1].StartAt)
	require.Equal(t, sampled, stats.windows[1].EndAt)
}

func TestAntigravityUsageCacheDoesNotShareMutableGroupsOrExpiredStats(t *testing.T) {
	expired := time.Now().Add(-time.Minute)
	usage := &UsageInfo{AntigravityQuotaGroups: []*AntigravityQuotaGroup{{Models: []string{"a"}, Buckets: []*AntigravityQuotaBucket{{UsageProgress: UsageProgress{Utilization: 20, ResetsAt: &expired, WindowStats: &WindowStats{Cost: 100}}}}}}}
	clone := cloneAntigravityUsage(usage)
	clone.AntigravityQuotaGroups[0].Models[0] = "changed"
	clone.AntigravityQuotaGroups[0].Buckets[0].Utilization = 90
	require.Equal(t, "a", usage.AntigravityQuotaGroups[0].Models[0])
	require.Equal(t, 20.0, usage.AntigravityQuotaGroups[0].Buckets[0].Utilization)
	require.Nil(t, clone.AntigravityQuotaGroups[0].Buckets[0].WindowStats)
	require.NotNil(t, usage.AntigravityQuotaGroups[0].Buckets[0].WindowStats)
}
