package service

import (
	"cmp"
	"context"
	"math"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/gin-gonic/gin"
)

const (
	SettingKeyAdaptiveAccountSchedulingEnabled = "adaptive_account_scheduling_enabled"
	adaptiveMaxEntries                         = 4096
	adaptiveSampleLifetime                     = 15 * time.Minute
)

// Only retain aggregate measurements. Use a bounded FIFO for model names
// supplied by clients, without a background cleanup job or per-request I/O.
type adaptiveAccountScheduler struct {
	mu    sync.RWMutex
	stats map[adaptiveKey]adaptiveStat
	keys  []adaptiveKey
	next  int
}

type adaptiveKey struct {
	accountID int64
	model     string
}

type adaptiveStat struct {
	last      time.Time
	samples   int
	failures  float64
	ttft      float64
	cacheHits float64
}

func (s *SettingService) loadAdaptiveScheduling(ctx context.Context) error {
	values, err := s.settingRepo.GetMultiple(ctx, []string{SettingKeyAdaptiveAccountSchedulingEnabled})
	if err != nil {
		return err
	}
	s.setAdaptiveScheduling(values[SettingKeyAdaptiveAccountSchedulingEnabled] == "true")
	return nil
}

func (s *SettingService) setAdaptiveScheduling(enabled bool) {
	if !enabled {
		s.adaptiveScheduler.Store(nil)
	} else if s.adaptiveScheduler.Load() == nil {
		s.adaptiveScheduler.CompareAndSwap(nil, &adaptiveAccountScheduler{stats: make(map[adaptiveKey]adaptiveStat)})
	}
}

func (s *SettingService) adaptive() *adaptiveAccountScheduler {
	if s == nil {
		return nil
	}
	return s.adaptiveScheduler.Load()
}

func (s *SettingService) recordAdaptiveUsage(log *UsageLog) {
	a := s.adaptive()
	if a == nil || log == nil || log.RequestType == RequestTypeCyberBlocked {
		return
	}
	model := log.RequestedModel
	if model == "" {
		model = log.Model
	}
	a.observe(log.AccountID, model, true, log.FirstTokenMs, log.CacheReadTokens > 0, time.Now())
}

// Only the final upstream failure is attributed. Local rejection, slot waits,
// cancelled requests and downstream write errors are not account failures.
func (s *SettingService) RecordAdaptiveFailure(c *gin.Context) {
	a := s.adaptive()
	if a == nil || c.Request == nil || c.Request.Context().Err() != nil || IsOpsRequestScopedError(c) {
		return
	}
	status := opsContextInt64(c, opsLastAttemptStatusKey)
	if status != http.StatusTooManyRequests && status < 500 && !(status == 0 && opsContextInt64(c, OpsUpstreamTransportErrorKey) > 0) {
		return
	}
	ctx := c.Request.Context()
	id, _ := ctx.Value(ctxkey.AccountID).(int64)
	model, _ := ctx.Value(ctxkey.Model).(string)
	a.observe(id, model, false, nil, false, time.Now())
}

func (a *adaptiveAccountScheduler) observe(id int64, model string, success bool, first *int, hit bool, now time.Time) {
	model = strings.TrimSpace(model)
	if id <= 0 || model == "" || len(model) > 256 {
		return
	}
	key := adaptiveKey{id, model}
	a.mu.Lock()
	defer a.mu.Unlock()
	stat, found := a.stats[key]
	if !found {
		key.model = strings.Clone(model)
		if len(a.keys) < adaptiveMaxEntries {
			a.keys = append(a.keys, key)
		} else {
			delete(a.stats, a.keys[a.next])
			a.keys[a.next] = key
			a.next = (a.next + 1) % adaptiveMaxEntries
		}
	}
	if now.Sub(stat.last) >= adaptiveSampleLifetime {
		stat = adaptiveStat{}
	}
	stat.last = now
	stat.samples++
	// Smooth over recent requests; never use the request's upload or queue time.
	const alpha = 0.2
	stat.failures *= 1 - alpha
	if !success {
		stat.failures += alpha
	} else {
		stat.cacheHits *= 1 - alpha
		if hit {
			stat.cacheHits += alpha
		}
		if first != nil && *first > 0 {
			ms := float64(min(*first, 30000))
			if stat.ttft == 0 {
				stat.ttft = ms
			} else {
				stat.ttft += alpha * (ms - stat.ttft)
			}
		}
	}
	a.stats[key] = stat
}

// The correction is in load percentage points, never an eligibility threshold.
// A cold account retains its normal ranking. Stale observations fade to zero.
func (a *adaptiveAccountScheduler) adjustment(id int64, model string, now time.Time) int {
	a.mu.RLock()
	stat := a.stats[adaptiveKey{id, model}]
	a.mu.RUnlock()
	age := now.Sub(stat.last)
	if stat.samples < 3 || age >= adaptiveSampleLifetime {
		return 0
	}
	delta := 30*stat.failures - 5*stat.cacheHits
	if stat.ttft > 0 {
		delta += 10 * (stat.ttft - 3000) / (stat.ttft + 3000)
	}
	confidence := math.Min(1, float64(stat.samples)/8) * (1 - math.Max(0, age.Seconds())/adaptiveSampleLifetime.Seconds())
	return int(math.Round(math.Max(-15, math.Min(30, delta)) * confidence))
}

// Non-batched selectors compare only equal-priority candidates. Use one
// snapshot per selection so that concurrent reports cannot change sort order.
func (s *SettingService) adaptiveDeltas(model string, accounts []*Account) map[int64]int {
	a := s.adaptive()
	if a == nil || len(accounts) < 2 {
		return nil
	}
	now := time.Now()
	model = strings.TrimSpace(model)
	deltas := make(map[int64]int, len(accounts))
	for _, account := range accounts {
		deltas[account.ID] = a.adjustment(account.ID, model, now)
	}
	return deltas
}

func (s *SettingService) adjustCandidateLoads(candidates []accountWithLoad, model string) {
	a := s.adaptive()
	if a == nil || len(candidates) < 2 {
		return
	}
	now := time.Now()
	model = strings.TrimSpace(model)
	for i := range candidates {
		item := &candidates[i]
		item.adaptiveDelta = a.adjustment(item.account.ID, model, now)
	}
}

func (a accountWithLoad) schedulingLoad() int {
	return a.loadInfo.LoadRate + a.adaptiveDelta
}

func (s *SettingService) compareAccountPriority(left, right *Account, model string) int {
	if left.Priority != right.Priority {
		return cmp.Compare(left.Priority, right.Priority)
	}
	a := s.adaptive()
	if a == nil {
		return 0
	}
	now := time.Now()
	model = strings.TrimSpace(model)
	return cmp.Compare(a.adjustment(left.ID, model, now), a.adjustment(right.ID, model, now))
}
