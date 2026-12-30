package service

import (
	"container/list"
	"context"
	"encoding/json"
	"math"
	"strings"
	"sync"
	"time"
)

// QuotaAnomaly reports percentage points, not an inferred dollar balance.
// ExpectedUse is absent until a prior interval supports an estimate.
type QuotaAnomaly struct {
	Window      string    `json:"window"`
	State       string    `json:"state"`
	SampledAt   time.Time `json:"sampled_at"`
	ValidUntil  time.Time `json:"valid_until"`
	PreviousAt  time.Time `json:"previous_at,omitzero"`
	UsedChange  *float64  `json:"used_change,omitempty"`
	ExpectedUse *float64  `json:"expected_use,omitempty"`
	CostChange  *float64  `json:"cost_change,omitempty"`
	Requests    *int64    `json:"requests,omitempty"`
}

type quotaScope struct {
	platform, kind, dimension, plan, tier string
	multiplier                            float64
}

type quotaPoint struct {
	at, reset time.Time
	used      float64
	cost      float64
	requests  int64
}

type quotaSeries struct {
	scope         quotaScope
	anchor, last  quotaPoint
	pointsPerCost float64
	result        QuotaAnomaly
}

type quotaAccountHistory struct {
	id      int64
	resetAt time.Time
	windows map[string]quotaSeries
}

// Bound retained state even if accounts are repeatedly created and removed.
// Each account keeps at most four windows, without credentials or raw payloads.
type quotaHistory struct {
	mu       sync.Mutex
	accounts map[int64]*list.Element
	recent   list.List
}

var observedQuotas quotaHistory

func (h *quotaHistory) account(id int64) *quotaAccountHistory {
	if h.accounts == nil {
		h.accounts = make(map[int64]*list.Element)
	}
	if e := h.accounts[id]; e != nil {
		h.recent.MoveToFront(e)
		return e.Value.(*quotaAccountHistory)
	}
	if h.recent.Len() >= 4096 {
		old := h.recent.Remove(h.recent.Back()).(*quotaAccountHistory)
		delete(h.accounts, old.id)
	}
	a := &quotaAccountHistory{id: id, windows: make(map[string]quotaSeries)}
	h.accounts[id] = h.recent.PushFront(a)
	return a
}

// NoteQuotaReset fences cached pre-reset observations, even when the provider
// leaves the scheduled reset time unchanged after a manual credit redemption.
func NoteQuotaReset(id int64, at time.Time) {
	if id <= 0 || at.IsZero() {
		return
	}
	observedQuotas.mu.Lock()
	defer observedQuotas.mu.Unlock()
	observedQuotas.account(id).reset(at)
}

func (a *quotaAccountHistory) reset(at time.Time) {
	if at.After(a.resetAt) {
		a.resetAt = at
		for k, s := range a.windows {
			if !s.anchor.at.After(at) {
				delete(a.windows, k)
			}
		}
	}
}

func (h *quotaHistory) observe(id int64, scope quotaScope, p quotaPoint, result QuotaAnomaly, resetAt time.Time) QuotaAnomaly {
	h.mu.Lock()
	defer h.mu.Unlock()
	a := h.account(id)
	a.reset(resetAt)
	if !p.at.After(a.resetAt) {
		result.State = "reset"
		return result
	}
	s, ok := a.windows[result.Window]
	switch {
	case ok && p.at.Before(s.last.at):
		result.State = "stale"
		return result
	case !ok:
		result.State = "insufficient"
	case s.scope != scope:
		result.State = "plan_changed"
	case !p.reset.Equal(s.last.reset):
		result.State = "reset"
	case p.at.Equal(s.last.at):
		if p.used == s.last.used && p.requests == s.last.requests && p.cost == s.last.cost {
			return s.result
		}
		// A re-read or backfill is not a new observation.
		result.State = "insufficient"
	case p.at.Sub(s.last.at) > 24*time.Hour || p.requests < s.last.requests || p.cost < s.last.cost ||
		(p.requests == s.last.requests && p.cost != s.last.cost):
		result.State = "insufficient"
	default:
		s.compare(p, &result)
		s.last, s.result = p, result
		a.windows[result.Window] = s
		return result
	}
	a.windows[result.Window] = quotaSeries{scope: scope, anchor: p, last: p, result: result}
	return result
}

func (s *quotaSeries) compare(p quotaPoint, result *QuotaAnomaly) {
	used, cost, requests := p.used-s.last.used, p.cost-s.last.cost, p.requests-s.last.requests
	result.PreviousAt = s.last.at
	result.UsedChange, result.CostChange, result.Requests = &used, &cost, &requests
	result.State = "insufficient"
	// Never use the interval under test to predict itself. A minimum absolute
	// gap protects against percentage rounding and small billing delays.
	if used <= -5 {
		result.State = "unexpected_reset"
		s.anchor, s.pointsPerCost = p, 0
		return
	}
	if used >= 10 && requests == 0 && cost == 0 {
		result.State = "consumption"
	} else if expected := cost * s.pointsPerCost; expected > 0 && finiteQuotaNumber(expected) && s.last.used < 100 {
		expected = math.Min(expected, 100-s.last.used)
		result.ExpectedUse = &expected
		switch {
		case used >= 10 && used >= 2*expected:
			result.State = "consumption"
		case math.Abs(used-expected) >= math.Max(5, expected*0.5):
			result.State = "estimate_deviation"
		default:
			result.State = "observed"
		}
	}
	if result.State == "consumption" || result.State == "estimate_deviation" {
		s.anchor = p
		return
	}
	if p.requests-s.anchor.requests >= 5 && p.used-s.anchor.used >= 5 && p.cost > s.anchor.cost {
		s.pointsPerCost = (p.used - s.anchor.used) / (p.cost - s.anchor.cost)
		s.anchor = p
	}
}

// QuotaAnomalies consumes the observations already obtained by account usage.
// Anthropic's window_stats end at the sample. Codex's normal totals run up to
// the read, so use the existing single cached local SQL batch with an exact end.
func (s *AccountUsageService) QuotaAnomalies(ctx context.Context, account *Account, usage *UsageInfo) []QuotaAnomaly {
	return s.quotaAnomalies(ctx, account, usage, nil)
}

func (s *AccountUsageService) quotaAnomalies(ctx context.Context, account *Account, usage *UsageInfo, aligned map[string]*WindowStats) []QuotaAnomaly {
	if account == nil || account.ID <= 0 || account.IsSyntheticUITest() || usage == nil || s.cache == nil ||
		usage.Error != "" || usage.ErrorCode != "" || usage.IsForbidden || usage.NeedsReauth {
		return nil
	}
	if _, ok := s.usageLogRepo.(quotaStatsReader); !ok {
		return nil
	}
	openAI := account.Platform == PlatformOpenAI && (account.IsOpenAIOAuth() || account.IsCPR())
	if !openAI && !account.IsAnthropicOAuthOrSetupToken() {
		return nil
	}
	now := time.Now()
	scope := quotaScope{platform: account.Platform, kind: account.Type, dimension: account.QuotaDimension,
		plan: account.GetCredential("plan_type"), multiplier: account.BillingRateMultiplier()}
	age := 24 * time.Hour
	var resetAt time.Time
	if openAI {
		age = openAIProbeCacheTTL
		if account.IsCPR() {
			scope.tier = account.GetExtraString(CPRPlanTypeExtraKey)
		}
		if state := openAIAutoResetStateFromExtra(account.Extra); state != nil {
			switch state.Status {
			case OpenAIAutoResetStatusResetting:
				return nil
			case OpenAIAutoResetStatusSuccess:
				resetAt, _ = parseTime(state.LastResultAt)
				if resetAt.IsZero() || resetAt.After(now) {
					return nil
				}
			}
		}
	} else if sub := usage.AnthropicSubscription; sub != nil {
		if sub.Status == "expired" || (sub.ExpiresAt != nil && !sub.ExpiresAt.After(now)) {
			return nil
		}
		scope.plan, scope.tier = sub.Tier, sub.RateLimitTier
	}
	scope.plan = strings.ToLower(strings.TrimSpace(scope.plan))
	scope.tier = strings.ToLower(strings.TrimSpace(scope.tier))
	if scope.plan == "" {
		scope.plan = scope.tier
	}
	if scope.plan == "" || scope.plan == "unknown" || scope.plan == "abnormal" {
		return nil
	}

	type target struct {
		key      string
		progress *UsageProgress
		duration time.Duration
		sampled  *time.Time
	}
	targets := []target{
		{"5h", usage.FiveHour, 5 * time.Hour, usage.UpdatedAt},
		{"7d", usage.SevenDay, 7 * 24 * time.Hour, usage.UpdatedAt},
	}
	if !openAI {
		targets = append(targets, target{"sonnet", usage.SevenDaySonnet, 7 * 24 * time.Hour, usage.UpdatedAt})
		if f := usage.SevenDayFable; f != nil {
			targets = append(targets, target{"fable", f, 7 * 24 * time.Hour, f.SampledAt})
		}
	}
	var results []QuotaAnomaly
	var windows []QuotaStatsWindow
	type observation struct {
		result   QuotaAnomaly
		progress *UsageProgress
	}
	var observations []observation
	for _, t := range targets {
		p, at := t.progress, t.sampled
		if p == nil || at == nil || at.IsZero() || at.After(now) || p.ResetsAt == nil || p.UtilizationUnknown ||
			!finiteQuotaNumber(p.Utilization) || p.Utilization < 0 || p.Utilization > 100 ||
			!p.ResetsAt.After(*at) || !p.ResetsAt.Add(-t.duration).Before(*at) {
			continue
		}
		if (openAI || usage.Source == "passive") && !observedQuota(account, t.key, p.Utilization) {
			continue
		}
		until := at.Add(age)
		if p.ResetsAt.Before(until) {
			until = *p.ResetsAt
		}
		if !until.After(now) {
			state := "stale"
			if !p.ResetsAt.After(now) {
				state = "reset"
			}
			results = append(results, QuotaAnomaly{Window: t.key, State: state, SampledAt: *at, ValidUntil: until})
			continue
		}
		result := QuotaAnomaly{Window: t.key, SampledAt: *at, ValidUntil: until}
		observations = append(observations, observation{result, p})
		if openAI {
			windows = append(windows, QuotaStatsWindow{Key: t.key, StartAt: p.ResetsAt.Add(-t.duration), EndAt: *at})
		}
	}
	if openAI && aligned == nil && len(windows) > 0 {
		aligned = s.quotaWindowStats(ctx, account.ID, []int64{account.ID}, windows)
	}
	for _, o := range observations {
		stats := o.progress.WindowStats
		if openAI {
			stats = aligned[o.result.Window]
		}
		if stats == nil || stats.Requests < 0 || !finiteQuotaNumber(stats.Cost) || stats.Cost < 0 ||
			!o.result.ValidUntil.After(time.Now()) {
			continue
		}
		p := quotaPoint{o.result.SampledAt, *o.progress.ResetsAt, o.progress.Utilization, stats.Cost, stats.Requests}
		results = append(results, observedQuotas.observe(account.ID, scope, p, o.result, resetAt))
	}
	return results
}

func observedQuota(account *Account, key string, used float64) bool {
	field, scale := "codex_"+key+"_used_percent", 1.0
	if account.Platform == PlatformAnthropic {
		scale = 100
		switch key {
		case "5h":
			field = "session_window_utilization"
			// estimateSetupTokenUsage accepts only these two stored types.
			switch account.Extra[field].(type) {
			case float64, json.Number:
			default:
				return false
			}
		case "7d":
			field = "passive_usage_7d_utilization"
		default:
			return key == "fable"
		}
	}
	value, ok := resolveAccountExtraNumber(account.Extra, field)
	return ok && value*scale == used
}
