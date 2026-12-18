package service

import (
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func cleanupQuotaObservation(t *testing.T, id int64) {
	t.Helper()
	t.Cleanup(func() {
		observedQuotas.mu.Lock()
		defer observedQuotas.mu.Unlock()
		if e := observedQuotas.accounts[id]; e != nil {
			observedQuotas.recent.Remove(e)
			delete(observedQuotas.accounts, id)
		}
	})
}

func TestQuotaAnomalyHistoricalIntervals(t *testing.T) {
	now := time.Now().UTC()
	for _, tc := range []struct {
		name, state string
		used, cost  float64
		requests    int64
	}{
		{"normal", "observed", 40, 15, 12},
		{"high", "consumption", 55, 15, 12},
		{"lower", "estimate_deviation", 31, 15, 12},
		{"without requests", "consumption", 43, 10, 10},
		{"early reset", "unexpected_reset", 0, 10, 10},
		{"rounding", "insufficient", 29.8, 10, 10},
		{"rewritten stats", "insufficient", 12, 5, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var h quotaHistory
			sample := func(offset int, used, cost float64, requests int64) QuotaAnomaly {
				at := now.Add(time.Duration(offset) * time.Minute)
				return h.observe(1, quotaScope{plan: "pro"}, quotaPoint{at, now.Add(time.Hour), used, cost, requests},
					QuotaAnomaly{Window: "5h", SampledAt: at}, time.Time{})
			}
			require.Equal(t, "insufficient", sample(0, 20, 5, 5).State)
			// The initial cumulative spend is not an estimate of the whole cycle.
			require.Equal(t, "insufficient", sample(1, 30, 10, 10).State)
			got := sample(2, tc.used, tc.cost, tc.requests)
			require.Equal(t, tc.state, got.State)
			if tc.cost == 15 {
				require.Equal(t, 10.0, *got.ExpectedUse)
			}
			require.Equal(t, got, sample(2, tc.used, tc.cost, tc.requests))
			require.Equal(t, "stale", sample(1, 99, 12, 11).State)
			require.Equal(t, got, sample(2, tc.used, tc.cost, tc.requests))
		})
	}
}

func TestQuotaAnomalyScopeAndReset(t *testing.T) {
	var h quotaHistory
	now := time.Now().UTC()
	scope := quotaScope{plan: "pro"}
	p := quotaPoint{now, now.Add(time.Hour), 75, 5, 10}
	add := func(id int64, window string, reset time.Time) string {
		return h.observe(id, scope, p, QuotaAnomaly{Window: window, SampledAt: p.at}, reset).State
	}
	require.Equal(t, "insufficient", add(1, "5h", time.Time{}))
	p.at, p.used = now.Add(time.Minute), 10
	require.Equal(t, "insufficient", add(2, "5h", time.Time{}))
	require.Equal(t, "insufficient", add(1, "7d", time.Time{}))
	scope.plan = "team"
	require.Equal(t, "plan_changed", add(1, "5h", time.Time{}))
	p.at, p.reset, p.used = now.Add(2*time.Minute), now.Add(2*time.Hour), 0
	require.Equal(t, "reset", add(1, "5h", time.Time{}))
	p.at, p.used = now.Add(3*time.Minute), 95
	require.Equal(t, "reset", add(1, "5h", p.at))
	require.Equal(t, "reset", add(1, "5h", time.Time{}))
	p.at, p.used = now.Add(4*time.Minute), 5
	require.Equal(t, "insufficient", add(1, "5h", time.Time{}))
}

func TestQuotaAnomalyCodexAlignedStats(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	reset := now.Add(time.Hour)
	at := now.Add(-3 * time.Minute)
	account := &Account{ID: 942301, Platform: PlatformOpenAI, Type: AccountTypeOAuth,
		Credentials: map[string]any{"plan_type": "plus"},
		Extra:       map[string]any{"codex_5h_used_percent": 20.0, "codex_7d_used_percent": 30.0},
	}
	cleanupQuotaObservation(t, account.ID)
	repo := &quotaStatsStub{result: map[string]*WindowStats{"5h": {Requests: 1, Cost: 2}, "7d": {Requests: 3, Cost: 4}}}
	s := &AccountUsageService{usageLogRepo: repo, cache: NewUsageCache()}
	usage := &UsageInfo{UpdatedAt: &at,
		FiveHour: &UsageProgress{ResetsAt: &reset, Utilization: 20, WindowStats: &WindowStats{Requests: 100, Cost: 999}},
		SevenDay: &UsageProgress{ResetsAt: &reset, Utilization: 30},
	}
	read := func() []QuotaAnomaly { return s.QuotaAnomalies(t.Context(), account, usage) }
	require.Len(t, read(), 2)
	require.Len(t, repo.windows, 2)
	require.Equal(t, at, repo.windows[0].EndAt)
	require.Equal(t, reset.Add(-5*time.Hour), repo.windows[0].StartAt)
	require.Equal(t, reset.Add(-7*24*time.Hour), repo.windows[1].StartAt)
	require.Len(t, read(), 2)
	require.Equal(t, 1, repo.calls)
	at = now.Add(-time.Minute)
	account.Extra["codex_5h_used_percent"] = 40.0
	usage.FiveHour.Utilization = 40
	usage.FiveHour.WindowStats.Cost = 1000
	usage.FiveHour.WindowStats.Requests++
	got := read()
	require.Equal(t, "consumption", got[0].State)
	require.Zero(t, *got[0].CostChange)
	require.Zero(t, *got[0].Requests)
	require.Equal(t, 2, repo.calls)
	NoteQuotaReset(account.ID, now)
	require.Equal(t, "reset", read()[0].State)
	at = now.Add(-openAIProbeCacheTTL)
	require.Equal(t, "stale", read()[0].State)
	require.Equal(t, 2, repo.calls)
}

func TestQuotaAnomalyRejectUnobserved(t *testing.T) {
	now := time.Now().UTC()
	at, reset := now.Add(-time.Minute), now.Add(time.Hour)
	a := &Account{ID: 942302, Platform: PlatformAnthropic, Type: AccountTypeSetupToken,
		Credentials: map[string]any{"plan_type": "pro"}, Extra: map[string]any{}}
	cleanupQuotaObservation(t, a.ID)
	s := &AccountUsageService{usageLogRepo: &quotaStatsStub{}, cache: NewUsageCache()}
	p := &UsageProgress{Utilization: 80, ResetsAt: &reset, WindowStats: &WindowStats{Requests: 5, Cost: 1}}
	u := &UsageInfo{UpdatedAt: &at, Source: "passive", FiveHour: p}
	read := func() []QuotaAnomaly { return s.QuotaAnomalies(t.Context(), a, u) }
	require.Empty(t, read(), "a status-based 80%% estimate is not a quota observation")
	a.Extra["session_window_utilization"] = "0.8"
	require.Empty(t, read(), "a value ignored by the passive reader cannot establish an observation")
	a.Extra["session_window_utilization"] = 0.8
	require.Equal(t, "insufficient", read()[0].State)
	u.ErrorCode = "quota_refresh_failed"
	require.Empty(t, read())
	u.ErrorCode, p.UtilizationUnknown = "", true
	require.Empty(t, read())
	p.UtilizationUnknown, p.WindowStats.Cost = false, math.NaN()
	require.Empty(t, read())
	p.WindowStats.Cost, at = 5, now.Add(time.Hour)
	require.Empty(t, read())
	at, reset = now.Add(-time.Hour), now.Add(-time.Minute)
	require.Equal(t, "reset", read()[0].State)
	reset = now.Add(time.Hour)
	a.Extra["synthetic_ui_test"] = true
	require.Empty(t, read())
	delete(a.Extra, "synthetic_ui_test")
	delete(a.Credentials, "plan_type")
	require.Empty(t, read())
}
