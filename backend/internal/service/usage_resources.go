package service

import (
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/sealedtemp"
	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/mem"
)

type UsageResources struct {
	CreatedAt           time.Time `json:"created_at"`
	CPUUsagePercent     *float64  `json:"cpu_usage_percent,omitempty"`
	CPUSource           string    `json:"cpu_source,omitempty"`
	MemoryUsedMB        *int64    `json:"memory_used_mb,omitempty"`
	MemoryTotalMB       *int64    `json:"memory_total_mb,omitempty"`
	MemoryUsagePercent  *float64  `json:"memory_usage_percent,omitempty"`
	MemorySource        string    `json:"memory_source,omitempty"`
	ContainerMemoryMB   *int64    `json:"container_memory_mb,omitempty"`
	CacheDiskUsedBytes  int64     `json:"cache_disk_used_bytes"`
	CacheDiskLimitBytes int64     `json:"cache_disk_limit_bytes"`
}

// UsageResourceSampler is shared by all callers of the Ops handler. Its zero
// value is ready to use. Sampling stops when nobody is polling.
type UsageResourceSampler struct {
	mu        sync.Mutex
	sampledAt time.Time
	last      UsageResources
	container OpsMetricsCollector
	host      cpu.TimesStat
}

func (s *UsageResourceSampler) Snapshot() UsageResources {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	age := now.Sub(s.sampledAt)
	if age < time.Second {
		return s.last
	}

	out := UsageResources{CreatedAt: now.UTC()}
	// Keep private CPU baselines: cpu.Percent(0, false) would also reset the
	// dashboard collector's interval. Prime both counters after an idle gap.
	containerCPU := s.container.tryCgroupCPUPercent(now)
	var hostCPU cpu.TimesStat
	if ticks, err := cpu.Times(false); err == nil && len(ticks) > 0 {
		hostCPU = ticks[0]
	}
	// The longest selectable polling interval is 60s. Allow room for network jitter.
	if age <= 2*time.Minute {
		out.setCPU(containerCPU, s.host, hostCPU)
	}
	s.host = hostCPU

	current, _, ok := readCgroupMemoryBytes()
	host, _ := mem.VirtualMemory()
	out.setMemory(host, current, ok)
	out.CacheDiskUsedBytes, out.CacheDiskLimitBytes = sealedtemp.UsageBytes()
	s.sampledAt, s.last = now, out
	return out
}

func (r *UsageResources) setCPU(container *float64, prev, cur cpu.TimesStat) {
	if container != nil {
		r.CPUUsagePercent, r.CPUSource = container, "cgroup"
		return
	}
	// Linux already includes guest time in user/nice. Treat iowait as idle,
	// as in the stream governor.
	total := func(t cpu.TimesStat) float64 {
		return t.User + t.Nice + t.System + t.Idle + t.Iowait + t.Irq + t.Softirq + t.Steal
	}
	delta := total(cur) - total(prev)
	if total(prev) <= 0 || delta <= 0 || cur.Idle < prev.Idle || cur.Iowait < prev.Iowait {
		return
	}
	idle := cur.Idle - prev.Idle + (cur.Iowait - prev.Iowait)
	pct := roundTo1DP(clampFloat64(100*(1-idle/delta), 0, 100))
	r.CPUUsagePercent, r.CPUSource = &pct, "host"
}

func (r *UsageResources) setMemory(host *mem.VirtualMemoryStat, current uint64, ok bool) {
	// Even without a cgroup limit, memory.current is a valid separate reading.
	if ok {
		mb := int64(current / bytesPerMB)
		r.ContainerMemoryMB = &mb
	}
	if host != nil && host.Total > 0 {
		r.MemoryUsedMB, r.MemoryTotalMB, r.MemoryUsagePercent = resolveMemoryStats(0, 0, false, host)
		r.MemorySource = "host"
	}
}
