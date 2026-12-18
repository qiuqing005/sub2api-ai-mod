package service

import (
	"math"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/mem"
)

const (
	streamSampleInterval = 2 * time.Second
	streamSampleMaxAge   = 10 * time.Second
	maxStreamWorkers     = 4
)

type streamPressure struct {
	at                               time.Time
	cpu, memory, disk                bool
	cpuKnown, memoryKnown, diskKnown bool
}

type streamGovernor struct {
	last     atomic.Pointer[streamPressure]
	sampling atomic.Bool
	// Only the sampler accesses the two previous CPU samples.
	container OpsMetricsCollector
	host      cpu.TimesStat
}

var auditResources streamGovernor

func (g *streamGovernor) current(now time.Time) streamPressure {
	if p := g.last.Load(); p != nil && now.Sub(p.at) <= streamSampleMaxAge {
		return *p
	}
	return streamPressure{}
}

// Sample only while there are eligible streams. No polling goroutine when idle
// and no procfs I/O, waiting or system-wide CPU baseline changes on the caller.
func (g *streamGovernor) requestSample(now time.Time) {
	prev := g.current(now)
	if now.Sub(prev.at) < streamSampleInterval || !g.sampling.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer g.sampling.Store(false)
		if now.Sub(g.current(now).at) < streamSampleInterval {
			return
		}
		load, used, io := g.measure(now)
		next := prev.update(now, load, used, io)
		g.last.Store(&next)
	}()
}

func (g *streamGovernor) measure(now time.Time) (load, used, io float64) {
	load, used, io = -1, -1, -1
	if pct := g.container.tryCgroupCPUPercent(now); pct != nil {
		load = *pct
	}
	if samples, err := cpu.Times(false); err == nil && len(samples) > 0 {
		s := samples[0]
		total := func(t cpu.TimesStat) float64 {
			return t.User + t.Nice + t.System + t.Idle + t.Iowait + t.Irq + t.Softirq + t.Steal
		}
		delta := total(s) - total(g.host)
		if total(g.host) > 0 && delta > 0 && s.Idle >= g.host.Idle && s.Iowait >= g.host.Iowait {
			load = math.Max(load, 100*(1-(s.Idle-g.host.Idle+s.Iowait-g.host.Iowait)/delta))
		}
		g.host = s
	}
	if current, limit, ok := readCgroupMemoryBytes(); ok && limit > 0 {
		used = 100 * float64(current) / float64(limit)
	}
	if vm, err := mem.VirtualMemory(); err == nil && vm.Total > 0 {
		used = math.Max(used, 100*(1-float64(vm.Available)/float64(vm.Total)))
	}
	for _, path := range []string{"/sys/fs/cgroup/io.pressure", "/proc/pressure/io"} {
		if data, err := os.ReadFile(path); err == nil {
			io = math.Max(io, streamIOPressure(string(data)))
		}
	}
	return
}

func streamIOPressure(raw string) float64 {
	line, _, _ := strings.Cut(raw, "\n")
	if strings.HasPrefix(line, "some ") {
		for _, field := range strings.Fields(line) {
			if s, ok := strings.CutPrefix(field, "avg10="); ok {
				if value, err := strconv.ParseFloat(s, 64); err == nil && value >= 0 && value <= 100 {
					return value
				}
			}
		}
	}
	return -1
}

func (p streamPressure) update(now time.Time, cpuPct, memoryPct, ioPct float64) streamPressure {
	// Separate enter/exit thresholds. Missing signals revert to static policy.
	return streamPressure{
		at:       now,
		cpu:      cpuPct >= 85 || (p.cpu && cpuPct >= 70),
		memory:   memoryPct >= 80 || (p.memory && memoryPct >= 70),
		disk:     ioPct >= 10 || (p.disk && ioPct >= 4),
		cpuKnown: cpuPct >= 0, memoryKnown: memoryPct >= 0, diskKnown: ioPct >= 0,
	}
}

func (p streamPressure) policy() (workers int32, delay time.Duration) {
	switch {
	case p.cpu && p.memory:
		return 1, streamOffloadDelay
	case p.memory:
		return maxStreamWorkers, 50 * time.Millisecond
	case p.cpu:
		return 0, streamOffloadDelay
	default:
		return maxStreamWorkers, streamOffloadDelay
	}
}
