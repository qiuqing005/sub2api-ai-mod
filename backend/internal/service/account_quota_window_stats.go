package service

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"time"
)

// Provider adapters supply quota window statistics. The frontend uses the same
// cost / utilization calculation and display as the official OpenAI window.
type QuotaStatsWindow struct {
	Key         string    `json:"key"`
	StartAt     time.Time `json:"start_at"`
	EndAt       time.Time `json:"end_at"`
	Models      []string  `json:"models"`
	ModelPrefix string    `json:"model_prefix"`
}

type quotaStatsReader interface {
	GetQuotaWindowStats(context.Context, []int64, []QuotaStatsWindow) (map[string]*WindowStats, error)
}

type quotaStatsCacheEntry struct {
	signature string
	at        time.Time
	stats     map[string]*WindowStats
}

func finiteQuotaNumber(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }

func validQuotaObservation(sampledAt, resetAt, now time.Time) bool {
	return !sampledAt.IsZero() && !sampledAt.After(now.Add(time.Minute)) &&
		now.Sub(sampledAt) <= 24*time.Hour && resetAt.After(sampledAt) && resetAt.After(now)
}

// One cached SQL batch per account snapshot; never runs on the inference path.
func (s *AccountUsageService) quotaWindowStats(ctx context.Context, accountID int64, ids []int64, windows []QuotaStatsWindow) map[string]*WindowStats {
	return s.cachedQuotaWindowStats(ctx, accountID, ids, windows, windows, 0)
}

func (s *AccountUsageService) cachedQuotaWindowStats(ctx context.Context, accountID int64, ids []int64, windows, cacheWindows []QuotaStatsWindow, sharedTimeout time.Duration) map[string]*WindowStats {
	reader, ok := s.usageLogRepo.(quotaStatsReader)
	if !ok || s.cache == nil || len(windows) == 0 || ctx.Err() != nil {
		return nil
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	raw, _ := json.Marshal(struct {
		IDs     []int64
		Windows []QuotaStatsWindow
	}{ids, cacheWindows})
	signature := fmt.Sprintf("%x", sha256.Sum256(raw))
	cached := func() map[string]*WindowStats {
		if value, exists := s.cache.quotaStatsCache.Load(accountID); exists {
			entry := value.(*quotaStatsCacheEntry)
			if entry.signature == signature && time.Since(entry.at) < time.Minute {
				return entry.stats
			}
		}
		return nil
	}
	if stats := cached(); stats != nil {
		return stats
	}
	result := s.cache.quotaStatsFlight.DoChan(fmt.Sprintf("%d:%s", accountID, signature), func() (any, error) {
		if stats := cached(); stats != nil {
			return stats, nil
		}
		queryCtx := ctx
		if sharedTimeout > 0 {
			// A canceled page stops waiting, but cannot abort another caller's
			// identical query. The SQL itself has a separate hard deadline.
			var cancel context.CancelFunc
			queryCtx, cancel = context.WithTimeout(context.WithoutCancel(ctx), sharedTimeout)
			defer cancel()
		}
		stats, err := reader.GetQuotaWindowStats(queryCtx, ids, windows)
		if err == nil && queryCtx.Err() == nil {
			s.cache.quotaStatsCache.Store(accountID, &quotaStatsCacheEntry{signature: signature, at: time.Now(), stats: stats})
		}
		return stats, err
	})
	select {
	case <-ctx.Done():
		return nil
	case value := <-result:
		if value.Err != nil {
			return nil
		}
		stats, _ := value.Val.(map[string]*WindowStats)
		return stats
	}
}

// Billing history is optional enrichment: a slow query must not turn an
// already observed quota into a failed refresh.
const codexWindowStatsTimeout = 1500 * time.Millisecond

func (s *AccountUsageService) addCodexWindowStats(ctx context.Context, account *Account, usage *UsageInfo) {
	ctx, cancel := context.WithTimeout(ctx, codexWindowStatsTimeout)
	defer cancel()
	now := time.Now()
	targets := []struct {
		key      string
		progress **UsageProgress
		duration time.Duration
	}{
		{"5h", &usage.FiveHour, 5 * time.Hour},
		{"7d", &usage.SevenDay, 7 * 24 * time.Hour},
	}
	windows := make([]QuotaStatsWindow, 0, 4)
	for _, target := range targets {
		p := *target.progress
		start := codexWindowStatsStart(p, target.duration, now)
		if !start.Before(now) {
			continue
		}
		windows = append(windows, QuotaStatsWindow{Key: "live_" + target.key, StartAt: start, EndAt: now})
		// Anomaly comparisons must exclude requests newer than the observation.
		at := usage.UpdatedAt
		if at != nil && p != nil && p.ResetsAt != nil && p.ResetsAt.After(now) &&
			at.After(start) && !at.After(now) && now.Sub(*at) < openAIProbeCacheTTL &&
			usage.ErrorCode == "" && !p.UtilizationUnknown {
			windows = append(windows, QuotaStatsWindow{Key: target.key, StartAt: start, EndAt: *at})
		}
	}
	var stats map[string]*WindowStats
	if _, ok := s.usageLogRepo.(quotaStatsReader); ok && s.cache != nil {
		// Coalesce adjacent page loads without rounding the SQL timestamps or
		// reusing observations across a reset, another sample, or another row.
		keys := slices.Clone(windows)
		for i := range keys {
			if strings.HasPrefix(keys[i].Key, "live_") {
				keys[i].EndAt = now.Truncate(10 * time.Second)
				if keys[i].StartAt.Equal(now.Add(-5*time.Hour)) || keys[i].StartAt.Equal(now.Add(-7*24*time.Hour)) {
					keys[i].StartAt = keys[i].StartAt.Truncate(10 * time.Second)
				}
			}
		}
		stats = s.cachedQuotaWindowStats(ctx, account.ID, []int64{account.ID}, windows, keys, codexWindowStatsTimeout)
	} else {
		// Older repository adapters only support one live window at a time.
		stats = make(map[string]*WindowStats, 2)
		for _, w := range windows {
			if !strings.HasPrefix(w.Key, "live_") || ctx.Err() != nil {
				continue
			}
			if row, err := s.usageLogRepo.GetAccountWindowStats(ctx, account.ID, w.StartAt); err == nil && row != nil {
				stats[w.Key] = windowStatsFromAccountStats(row)
			}
		}
	}
	for _, target := range targets {
		row := stats["live_"+target.key]
		if row == nil {
			usage.WindowStatsUnavailable = true
			continue
		}
		if *target.progress == nil {
			*target.progress = &UsageProgress{UtilizationUnknown: true}
		}
		(*target.progress).WindowStats = row
	}
	if stats != nil {
		usage.QuotaAnomalies = s.quotaAnomalies(ctx, account, usage, stats)
	}
}

func (s *AccountUsageService) addAnthropicQuotaWindowStats(ctx context.Context, account *Account, usage *UsageInfo) {
	if usage == nil {
		return
	}
	var fableSampledAt *time.Time
	if p := usage.SevenDayFable; p != nil {
		fableSampledAt = p.SampledAt
	}
	targets := []struct {
		key      string
		progress *UsageProgress
		duration time.Duration
		prefix   string
		sampled  *time.Time
	}{
		{"5h", usage.FiveHour, 5 * time.Hour, "", usage.UpdatedAt},
		{"7d", usage.SevenDay, 7 * 24 * time.Hour, "", usage.UpdatedAt},
		{"sonnet", usage.SevenDaySonnet, 7 * 24 * time.Hour, "claude-sonnet-", usage.UpdatedAt},
		{"fable", usage.SevenDayFable, 7 * 24 * time.Hour, "claude-fable-", fableSampledAt},
	}
	for _, target := range targets {
		if target.progress != nil {
			target.progress.WindowStats = nil
		}
	}
	if account == nil || usage.Error != "" || usage.ErrorCode != "" {
		return
	}
	// Older passive snapshots lack a sampling timestamp. The official window
	// reader still reports account totals against a known, current reset.
	_, hasBatchReader := s.usageLogRepo.(quotaStatsReader)
	if !hasBatchReader || usage.UpdatedAt == nil {
		if s.cache != nil {
			s.addWindowStats(ctx, account, usage)
		}
	}
	if !hasBatchReader {
		return
	}
	now := time.Now()
	windows := []QuotaStatsWindow{}
	for _, target := range targets {
		p := target.progress
		if p == nil || p.ResetsAt == nil || target.sampled == nil || !validQuotaObservation(*target.sampled, *p.ResetsAt, now) {
			continue
		}
		start := p.ResetsAt.Add(-target.duration)
		if start.Before(*target.sampled) {
			windows = append(windows, QuotaStatsWindow{Key: target.key, StartAt: start, EndAt: *target.sampled, ModelPrefix: target.prefix})
		}
	}
	stats := s.quotaWindowStats(ctx, account.ID, []int64{account.ID}, windows)
	for _, target := range targets {
		if target.progress != nil && target.sampled != nil {
			target.progress.WindowStats = stats[target.key]
		}
	}
}

func (s *AccountUsageService) addAntigravityQuotaWindowStats(ctx context.Context, account *Account, usage *UsageInfo) {
	if usage == nil {
		return
	}
	for _, group := range usage.AntigravityQuotaGroups {
		for _, bucket := range group.Buckets {
			bucket.WindowStats = nil
		}
	}
	if account == nil || usage.UpdatedAt == nil || usage.ErrorCode != "" || usage.Error != "" {
		return
	}
	windows := []QuotaStatsWindow{}
	targets := map[string]*AntigravityQuotaBucket{}
	for _, group := range usage.AntigravityQuotaGroups {
		// Unknown membership must not count the entire account against every pool.
		if len(group.Models) == 0 {
			continue
		}
		for _, bucket := range group.Buckets {
			duration := antigravityQuotaWindowDuration(bucket.Window)
			if duration == 0 || bucket.ResetsAt == nil || !validQuotaObservation(*usage.UpdatedAt, *bucket.ResetsAt, time.Now()) {
				continue
			}
			start := bucket.ResetsAt.Add(-duration)
			if !start.Before(*usage.UpdatedAt) {
				continue
			}
			key := group.ID + ":" + bucket.ID
			windows = append(windows, QuotaStatsWindow{Key: key, StartAt: start, EndAt: *usage.UpdatedAt, Models: group.Models})
			targets[key] = bucket
		}
	}
	for key, stats := range s.quotaWindowStats(ctx, account.ID, []int64{account.ID}, windows) {
		if target := targets[key]; target != nil {
			target.WindowStats = stats
		}
	}
}

func cloneAntigravityUsage(info *UsageInfo) *UsageInfo {
	if info == nil {
		return nil
	}
	clone := *info
	clone.AntigravityQuota = make(map[string]*AntigravityModelQuota, len(info.AntigravityQuota))
	for id, quota := range info.AntigravityQuota {
		if quota != nil {
			copy := *quota
			clone.AntigravityQuota[id] = &copy
		}
	}
	clone.AntigravityQuotaGroups = make([]*AntigravityQuotaGroup, 0, len(info.AntigravityQuotaGroups))
	for _, group := range info.AntigravityQuotaGroups {
		copy := *group
		copy.Models = append([]string(nil), group.Models...)
		copy.Buckets = make([]*AntigravityQuotaBucket, 0, len(group.Buckets))
		for _, bucket := range group.Buckets {
			b := *bucket
			if b.ResetsAt != nil && !b.ResetsAt.After(time.Now()) {
				b.WindowStats = nil
			}
			copy.Buckets = append(copy.Buckets, &b)
		}
		clone.AntigravityQuotaGroups = append(clone.AntigravityQuotaGroups, &copy)
	}
	if info.FiveHour != nil {
		p := *info.FiveHour
		clone.FiveHour = &p
	}
	return &clone
}

func (s *AccountUsageService) getOpenCodeQuotaUsage(ctx context.Context, account *Account) (*UsageInfo, error) {
	ids := []int64{account.ID}
	if repo, ok := s.accountRepo.(openCodeGoUsageRepository); ok {
		siblings, err := repo.ListOpenCodeGoUsageGroupAccounts(ctx, []*Account{account})
		if err != nil {
			return nil, err
		}
		identity, _ := openCodeGoUsageGroupFingerprint(account)
		seen := map[int64]bool{account.ID: true}
		for i := range siblings {
			other := &siblings[i]
			if key, valid := openCodeGoUsageGroupFingerprint(other); !valid || key != identity {
				continue
			}
			if !seen[other.ID] {
				ids = append(ids, other.ID)
				seen[other.ID] = true
			}
			candidate, current := decodeOpenCodeGoUsageSnapshot(other.Extra), decodeOpenCodeGoUsageSnapshot(account.Extra)
			if candidate != nil && (current == nil || candidate.LastAttemptAt.After(current.LastAttemptAt)) {
				clone := *account
				clone.Extra = map[string]any{}
				for key, value := range account.Extra {
					clone.Extra[key] = value
				}
				clone.Extra[OpenCodeGoUsageSnapshotExtraKey] = other.Extra[OpenCodeGoUsageSnapshotExtraKey]
				account = &clone
			}
		}
	}
	snapshot := decodeOpenCodeGoUsageSnapshot(account.Extra)
	usage := &UsageInfo{Source: "passive"}
	if snapshot == nil || snapshot.Data == nil {
		return usage, nil
	}
	data := *snapshot.Data
	for _, p := range []*OpenCodeGoUsageWindow{&data.Rolling, &data.Weekly, &data.Monthly} {
		p.WindowStats = nil
	}
	usage.OpenCodeGoUsage, usage.UpdatedAt = &data, snapshot.FetchedAt
	if snapshot.Status != "ok" || snapshot.FetchedAt == nil {
		return usage, nil
	}
	// Monthly reset alone does not establish the calendar's start. Keep its
	// official percentage, without a guessed cost window or a second estimator.
	targets := []struct {
		key      string
		progress *OpenCodeGoUsageWindow
		duration time.Duration
	}{
		{"rolling", &data.Rolling, 5 * time.Hour}, {"weekly", &data.Weekly, 7 * 24 * time.Hour},
	}
	windows := []QuotaStatsWindow{}
	for _, target := range targets {
		start := target.progress.ResetsAt.Add(-target.duration)
		if validQuotaObservation(*snapshot.FetchedAt, target.progress.ResetsAt, time.Now()) && start.Before(*snapshot.FetchedAt) {
			windows = append(windows, QuotaStatsWindow{Key: target.key, StartAt: start, EndAt: *snapshot.FetchedAt})
		}
	}
	stats := s.quotaWindowStats(ctx, account.ID, ids, windows)
	for _, target := range targets {
		target.progress.WindowStats = stats[target.key]
	}
	return usage, nil
}

func (s *AccountUsageService) addGrokQuotaWindowStats(ctx context.Context, account *Account, usage *UsageInfo) {
	if usage == nil {
		return
	}
	for _, p := range []*UsageProgress{usage.SevenDay, usage.ThirtyDay} {
		if p != nil {
			p.WindowStats = nil
		}
	}
	if account == nil || usage.GrokBilling == nil || usage.Error != "" || usage.ErrorCode != "" {
		return
	}
	billing, now := usage.GrokBilling, time.Now()
	windows := []QuotaStatsWindow{}
	for _, weekly := range []bool{true, false} {
		key, sampledRaw, progress := "monthly", billing.MonthlyUpdatedAt, usage.ThirtyDay
		if weekly {
			key, sampledRaw, progress = "weekly", billing.WeeklyUpdatedAt, usage.SevenDay
		}
		sampledAt, err := parseTime(sampledRaw)
		start, valid := currentGrokBillingWindow(billing, weekly, now)
		if !valid || err != nil || progress == nil || progress.ResetsAt == nil || !validQuotaObservation(sampledAt, *progress.ResetsAt, now) || !start.Before(sampledAt) {
			continue
		}
		windows = append(windows, QuotaStatsWindow{Key: key, StartAt: start, EndAt: sampledAt})
	}
	stats := s.quotaWindowStats(ctx, account.ID, []int64{account.ID}, windows)
	if usage.SevenDay != nil {
		usage.SevenDay.WindowStats = stats["weekly"]
	}
	if usage.ThirtyDay != nil {
		usage.ThirtyDay.WindowStats = stats["monthly"]
	}
}

func ValidQuotaStatsWindows(windows []QuotaStatsWindow) bool {
	if len(windows) == 0 || len(windows) > 128 {
		return false
	}
	for _, w := range windows {
		if strings.TrimSpace(w.Key) == "" || !w.StartAt.Before(w.EndAt) || w.EndAt.Sub(w.StartAt) > 35*24*time.Hour || len(w.Models) > 128 {
			return false
		}
	}
	return true
}
