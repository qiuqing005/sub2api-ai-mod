package service

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/pkg/sealedtemp"
)

const memorySettingsKey = "memory_settings"

// Persist a single policy, independent of the consumers' opt-in flags.
type MemorySettings struct {
	BudgetMode    string `json:"budget_mode"`
	BudgetMiB     int64  `json:"budget_mib"`
	DiskMiB       int64  `json:"disk_mib"`
	Preallocate   bool   `json:"preallocate"`
	AllowOverflow bool   `json:"allow_overflow"`
	ExtraMiB      int64  `json:"extra_mib"`
	MinFreeMiB    int64  `json:"min_free_mib"`
}

func defaultMemorySettings() MemorySettings {
	return MemorySettings{BudgetMode: "auto", BudgetMiB: 2048, DiskMiB: 4096, ExtraMiB: 8192, MinFreeMiB: 5120}
}

func (m MemorySettings) validate() error {
	switch m.BudgetMode {
	case "auto", "custom", "off":
	default:
		return infraerrors.BadRequest("INVALID_MEMORY_SETTINGS", "Unknown request body budget mode")
	}
	for _, size := range []int64{m.BudgetMiB, m.DiskMiB, m.ExtraMiB, m.MinFreeMiB} {
		if size < 1 || size > 1<<20 {
			return infraerrors.BadRequest("INVALID_MEMORY_SETTINGS", "Capacity must be between 1 and 1048576 MiB")
		}
	}
	return nil
}

func parseMemorySettings(raw string) *MemorySettings {
	var m MemorySettings
	if raw == "" || json.Unmarshal([]byte(raw), &m) != nil || m.validate() != nil {
		m = defaultMemorySettings()
	}
	return &m
}

func (m *MemorySettings) writeUpdates(updates map[string]string) error {
	if m == nil {
		return nil
	}
	if err := m.validate(); err != nil {
		return err
	}
	raw, err := json.Marshal(m)
	if err != nil {
		return err
	}
	updates[memorySettingsKey] = string(raw)
	return nil
}

type memoryRuntime struct {
	mu      sync.Mutex
	active  *MemorySettings
	budget  *httputil.BodyMemoryBudget
	startup int64
}

func (m *memoryRuntime) applyLocked(next MemorySettings) {
	m.active = &next
	if m.budget != nil {
		m.budget.SetLimit(m.limitLocked())
	}
	cfg := sealedtemp.Config{Base: next.DiskMiB << 20, Preallocate: next.Preallocate, MinFree: next.MinFreeMiB << 20}
	if next.AllowOverflow {
		cfg.Extra = next.ExtraMiB << 20
	}
	sealedtemp.Configure(cfg)
}

func (m *memoryRuntime) limitLocked() int64 {
	if m.active != nil {
		switch m.active.BudgetMode {
		case "custom":
			return m.active.BudgetMiB << 20
		case "off":
			return 0
		}
	}
	return m.startup
}

// Bind once for all gateway routes. Auto restores the resolved boot value,
// including an explicit zero from YAML or the environment.
func (s *SettingService) GatewayBodyBudget(startup int64) *httputil.BodyMemoryBudget {
	if s == nil {
		return httputil.NewBodyMemoryBudget(startup)
	}
	m := &s.memory
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.budget == nil {
		m.startup = startup
		m.budget = httputil.NewBodyMemoryBudget(m.limitLocked())
	}
	return m.budget
}

func (s *SettingService) loadMemorySettings(ctx context.Context) error {
	values, err := s.settingRepo.GetMultiple(ctx, []string{memorySettingsKey, drainSettingsKey, gatewayEnhancementsKey})
	if err == nil {
		s.memory.initialize(parseMemorySettings(values[memorySettingsKey]))
		s.drainSettings.CompareAndSwap(nil, s.parseDrainSettings(values[drainSettingsKey]))
		s.gatewayPolicy.CompareAndSwap(nil, newGatewayPolicy(parseGatewayEnhancements(values[gatewayEnhancementsKey]), nil))
	}
	return err
}

// A later admin read can recover a failed startup load, but can never
// overwrite a policy committed while that read was outstanding.
func (m *memoryRuntime) initialize(settings *MemorySettings) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.active == nil && settings != nil {
		m.applyLocked(*settings)
	}
}

func (s *SettingService) persistSystemSettings(ctx context.Context, updates map[string]string) error {
	raw, memoryChanged := updates[memorySettingsKey]
	drain, drainChanged := updates[drainSettingsKey]
	gateway, gatewayChanged := updates[gatewayEnhancementsKey]
	if !memoryChanged && !drainChanged && !gatewayChanged {
		return s.settingRepo.SetMultiple(ctx, updates)
	}
	// Publish runtime policies in the same order as their committed writes.
	s.memory.mu.Lock()
	defer s.memory.mu.Unlock()
	if err := s.settingRepo.SetMultiple(ctx, updates); err != nil {
		return err
	}
	if memoryChanged {
		s.memory.applyLocked(*parseMemorySettings(raw))
	}
	if drainChanged {
		s.drainSettings.Store(s.parseDrainSettings(drain))
	}
	if gatewayChanged {
		s.gatewayPolicy.Store(newGatewayPolicy(parseGatewayEnhancements(gateway), s.gatewayPolicy.Load()))
	}
	return nil
}

type MemoryStats struct {
	StartupBytes int64            `json:"startup_bytes"`
	LimitBytes   int64            `json:"limit_bytes"`
	UsedBytes    int64            `json:"used_bytes"`
	Disk         sealedtemp.Stats `json:"disk"`
	Resources    ResourceStats    `json:"resources"`
}

type ResourceStats struct {
	Strategy  string `json:"strategy"`
	DiskBusy  bool   `json:"disk_busy"`
	Rust      string `json:"rust"`
	Scans     uint64 `json:"scans"`
	Decodes   uint64 `json:"decodes"`
	Fallbacks uint64 `json:"fallbacks"`
}

func resourceStats() ResourceStats {
	result := ResourceStats{
		Strategy: "static", Rust: "go",
		Scans: nativeScanHits.Load(), Decodes: nativeDecodeHits.Load(), Fallbacks: nativeDecodeFallbacks.Load(),
	}
	if extensionEnabled(extRustCore) {
		result.Rust = "fallback"
		if nativeCoreReady {
			result.Rust = "active"
		}
	}
	if extensionEnabled(extSmartResources) {
		p := auditResources.current(time.Now())
		result.DiskBusy = p.disk
		switch {
		case p.at.IsZero() || (!extensionEnabled(extStreamBodyZstd) && !extensionEnabled(extStreamBodyDisk)):
			result.Strategy = "idle"
			result.DiskBusy = false
		case p.cpu && p.memory:
			result.Strategy = "limited"
		case p.cpu:
			result.Strategy = "paused"
		case p.memory:
			result.Strategy = "early"
		default:
			result.Strategy = "balanced"
		}
	}
	return result
}

func (s *SettingService) MemoryStats() MemoryStats {
	m := &s.memory
	m.mu.Lock()
	defer m.mu.Unlock()
	stats := MemoryStats{StartupBytes: m.startup, Disk: sealedtemp.Snapshot(), Resources: resourceStats()}
	if m.budget != nil {
		stats.LimitBytes, stats.UsedBytes = m.budget.Snapshot()
	}
	return stats
}
