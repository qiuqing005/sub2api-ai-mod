//go:build unit

package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func adaptiveFixture(model string) *SettingService {
	settings := &SettingService{}
	settings.setAdaptiveScheduling(true)
	slow, fast := 12000, 600
	for range 12 {
		settings.recordAdaptiveUsage(&UsageLog{AccountID: 1, RequestedModel: model, FirstTokenMs: &slow})
		settings.recordAdaptiveUsage(&UsageLog{AccountID: 2, RequestedModel: model, FirstTokenMs: &fast, CacheReadTokens: 35})
	}
	return settings
}

func TestAdaptiveSchedulingDefaultsAndExpiry(t *testing.T) {
	repo := &openAIAdvancedSchedulerSettingRepoStub{values: map[string]string{}}
	s := NewSettingService(repo, &config.Config{})
	require.NoError(t, s.loadAdaptiveScheduling(t.Context()))
	require.Nil(t, s.adaptive())
	repo.values[SettingKeyAdaptiveAccountSchedulingEnabled] = "true"
	require.NoError(t, s.loadAdaptiveScheduling(t.Context()))
	a := s.adaptive()
	require.NotNil(t, a)
	now := time.Now()
	for range 2 {
		a.observe(1, "m", false, nil, false, now)
	}
	require.Zero(t, a.adjustment(1, "m", now))
	for range 10 {
		a.observe(1, "m", false, nil, false, now)
		a.observe(2, "m", true, nil, true, now)
	}
	require.Positive(t, a.adjustment(1, "m", now))
	require.Negative(t, a.adjustment(2, "m", now))
	require.Zero(t, a.adjustment(1, "unrelated", now))
	require.Zero(t, a.adjustment(1, "m", now.Add(adaptiveSampleLifetime)))
	s.setAdaptiveScheduling(true)
	require.Same(t, a, s.adaptive())
	s.setAdaptiveScheduling(false)
	require.Nil(t, s.adaptive())
	s.setAdaptiveScheduling(true)
	require.Zero(t, s.adaptive().adjustment(1, "m", now))
}

func TestAdaptiveOpenAISelection(t *testing.T) {
	defer resetOpenAIAdvancedSchedulerSettingCacheForTest()
	for _, mode := range []string{"legacy", "load", "advanced"} {
		t.Run(mode, func(t *testing.T) {
			cfg := newSchedulerTestSubscriptionPriorityConfig()
			cfg.Gateway.Scheduling.LoadBatchEnabled = mode != "legacy"
			advanced := "false"
			if mode == "advanced" {
				advanced = "true"
			}
			group := int64(5)
			now := time.Now()
			accounts := []Account{
				{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true, Concurrency: 5, GroupIDs: []int64{group}},
				{ID: 2, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true, Concurrency: 5, GroupIDs: []int64{group}, LastUsedAt: &now},
			}
			const model = "gpt-5.1"
			settings := adaptiveFixture(model)
			load := &AccountLoadInfo{AccountID: 2}
			svc := &OpenAIGatewayService{
				cfg: cfg, settingService: settings, accountRepo: schedulerTestOpenAIAccountRepo{accounts: accounts},
				cache:              &schedulerTestGatewayCache{sessionBindings: map[string]int64{"openai:bound": 1}},
				rateLimitService:   newOpenAIAdvancedSchedulerRateLimitService(advanced),
				concurrencyService: NewConcurrencyService(schedulerTestConcurrencyCache{loadMap: map[int64]*AccountLoadInfo{2: load}}),
			}
			pick := func(session string, excluded map[int64]struct{}) int64 {
				result, _, err := svc.SelectAccountWithScheduler(t.Context(), &group, "", session, model, excluded, OpenAIUpstreamTransportAny, false)
				require.NoError(t, err)
				require.NotNil(t, result)
				if result.ReleaseFunc != nil {
					result.ReleaseFunc()
				}
				return result.Account.ID
			}
			require.EqualValues(t, 2, pick("", nil))
			require.EqualValues(t, 1, pick("bound", nil))
			require.EqualValues(t, 1, pick("", map[int64]struct{}{2: {}}))
			require.EqualValues(t, 2, pick("", map[int64]struct{}{1: {}}))
			if mode != "legacy" {
				// The preceding calls cached a zero-load snapshot. Model a new
				// reading, then a stale reading whose slot acquisition fails.
				svc.concurrencyService.SetAccountLoadBatchCacheTTL(0)
				load.LoadRate = 100
				require.EqualValues(t, 1, pick("", nil))
				load.LoadRate = 0
				svc.concurrencyService = NewConcurrencyService(schedulerTestConcurrencyCache{
					acquireResults: map[int64]bool{2: false},
				})
				selection, _, err := svc.SelectAccountWithScheduler(t.Context(), &group, "", "", model, nil, OpenAIUpstreamTransportAny, false)
				require.NoError(t, err)
				require.NotNil(t, selection)
				if selection.ReleaseFunc != nil {
					selection.ReleaseFunc()
				}
				require.False(t, selection.Account.ID == 2 && selection.Acquired)
				svc.concurrencyService = NewConcurrencyService(schedulerTestConcurrencyCache{})
			}
			settings.setAdaptiveScheduling(false)
			require.EqualValues(t, 1, pick("", nil))
		})
	}
}

func TestAdaptiveGatewaySelection(t *testing.T) {
	const model = "claude-3-5-sonnet-20241022"
	now := time.Now()
	repo := &mockAccountRepoForPlatform{accounts: []Account{
		{ID: 1, Platform: PlatformAnthropic, Priority: 1, Status: StatusActive, Schedulable: true, Concurrency: 5},
		{ID: 2, Platform: PlatformAnthropic, Priority: 1, Status: StatusActive, Schedulable: true, Concurrency: 5, LastUsedAt: &now},
	}, accountsByID: map[int64]*Account{}}
	for i := range repo.accounts {
		repo.accountsByID[repo.accounts[i].ID] = &repo.accounts[i]
	}
	svc := &GatewayService{accountRepo: repo, cache: &mockGatewayCacheForPlatform{}, cfg: testConfig(),
		settingService: adaptiveFixture(model), concurrencyService: NewConcurrencyService(schedulerTestConcurrencyCache{})}
	for _, batch := range []bool{true, false} {
		svc.cfg.Gateway.Scheduling.LoadBatchEnabled = batch
		for _, tc := range []struct{ priority, want int }{{1, 2}, {2, 1}} {
			repo.accounts[1].Priority = tc.priority
			result, err := svc.SelectAccountWithLoadAwareness(t.Context(), nil, "", model, nil, "", 0)
			require.NoError(t, err)
			require.EqualValues(t, tc.want, result.Account.ID)
			if result.ReleaseFunc != nil {
				result.ReleaseFunc()
			}
		}
	}
}

func TestAdaptiveOnlyUpstreamFailures(t *testing.T) {
	s := &SettingService{}
	s.setAdaptiveScheduling(true)
	for _, code := range []int{0, 400, 403, 429, 502} {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		ctx := context.WithValue(t.Context(), ctxkey.Model, "test")
		ctx = context.WithValue(ctx, ctxkey.AccountID, int64(1))
		c.Request = httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/responses", nil)
		RecordOpsUpstreamAttempt(c, 42, code, false)
		s.RecordAdaptiveFailure(c)
	}
	require.Equal(t, 2, s.adaptive().stats[adaptiveKey{1, "test"}].samples)
}

func TestAdaptiveConcurrentToggleAndBound(t *testing.T) {
	s := &SettingService{}
	s.setAdaptiveScheduling(true)
	now := time.Now()
	a := s.adaptive()
	for id := int64(1); id <= adaptiveMaxEntries+1; id++ {
		a.observe(id, "m", true, nil, false, now)
	}
	require.Len(t, a.stats, adaptiveMaxEntries)
	require.NotContains(t, a.stats, adaptiveKey{1, "m"})
	var wg sync.WaitGroup
	for n := range 4 {
		wg.Go(func() {
			for i := range 100 {
				if n == 0 {
					s.setAdaptiveScheduling(i%2 == 0)
				} else {
					s.recordAdaptiveUsage(&UsageLog{AccountID: int64(n), Model: "m"})
					s.compareAccountPriority(&Account{ID: 1}, &Account{ID: 2}, "m")
				}
			}
		})
	}
	wg.Wait()
}
