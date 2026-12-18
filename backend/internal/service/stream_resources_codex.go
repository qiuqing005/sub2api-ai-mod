package service

import (
	"sync"
	"time"
)

type CodexCompressionResources struct {
	Strategy    string    `json:"strategy"`
	SampleTime  time.Time `json:"sample_time"`
	CPU         bool      `json:"cpu"`
	Memory      bool      `json:"memory"`
	Disk        bool      `json:"disk"`
	Switches    uint64    `json:"switches"`
	Recoveries  uint64    `json:"recoveries"`
	Fast        uint64    `json:"fast"`
	Compact     uint64    `json:"compact"`
	WireDefault uint64    `json:"wire_default"`
}

type codexCompressionPolicy struct {
	fast, compact, reuse bool
}

// Only segmented buffers can shrink without copying the output on growth.
// Disk pressure already pauses audit staging. In-memory encoding does no I/O.
func (p streamPressure) compressionPolicy(device bool) codexCompressionPolicy {
	return codexCompressionPolicy{
		fast:    p.cpu && !device,
		compact: p.memory,
		reuse:   !p.memory,
	}
}

func (p streamPressure) compressionStrategy() string {
	switch {
	case p.at.IsZero():
		return "idle"
	case p.cpu && p.memory:
		return "fast_compact"
	case p.cpu:
		return "fast"
	case p.memory:
		return "compact"
	case p.disk:
		return "io_guard"
	default:
		return "balanced"
	}
}

type codexPressureHistory struct {
	mu sync.Mutex
	CodexCompressionResources
}

var codexPressureStats codexPressureHistory

// Count changes between fresh observed samples, not individual requests,
// and never report an expired sample as a recovery.
func (h *codexPressureHistory) observe(p streamPressure, device bool) codexCompressionPolicy {
	policy := p.compressionPolicy(device)
	h.mu.Lock()
	defer h.mu.Unlock()
	if p.at.After(h.SampleTime) {
		strategy := p.compressionStrategy()
		if !h.SampleTime.IsZero() && p.at.Sub(h.SampleTime) <= streamSampleMaxAge && h.Strategy != strategy {
			h.Switches++
			if strategy == "balanced" && (!h.CPU || p.cpuKnown) && (!h.Memory || p.memoryKnown) && (!h.Disk || p.diskKnown) {
				h.Recoveries++
			}
		}
		h.CPU, h.Memory, h.Disk = p.cpu, p.memory, p.disk
		h.SampleTime, h.Strategy = p.at, strategy
	}
	if policy.fast {
		h.Fast++
	}
	if policy.compact {
		h.Compact++
	}
	if device {
		h.WireDefault++
	}
	return policy
}

func codexPolicyFor(size int64, device bool) codexCompressionPolicy {
	if size < largeOpenAIRequestBytes || !extensionEnabled(extSmartResources) {
		return codexCompressionPolicy{}
	}
	now := time.Now()
	auditResources.requestSample(now)
	return codexPressureStats.observe(auditResources.current(now), device)
}

func snapshotCodexCompressionResources(now time.Time) CodexCompressionResources {
	codexPressureStats.mu.Lock()
	s := codexPressureStats.CodexCompressionResources
	codexPressureStats.mu.Unlock()
	if !extensionEnabled(extSmartResources) {
		s.Strategy = "static"
	} else if s.SampleTime.IsZero() || now.Sub(s.SampleTime) > streamSampleMaxAge {
		s.Strategy = "idle"
	}
	if s.Strategy == "static" || s.Strategy == "idle" {
		s.CPU, s.Memory, s.Disk = false, false, false
	}
	return s
}

func (p codexCompressionPolicy) capacity(n int) int {
	if p.compact {
		return min(n, 64<<10)
	}
	return n
}
