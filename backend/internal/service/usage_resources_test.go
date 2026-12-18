package service

import (
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/mem"
	"github.com/stretchr/testify/require"
)

func TestUsageResourcesMemorySources(t *testing.T) {
	host := &mem.VirtualMemoryStat{Used: 3 << 30, Total: 8 << 30}
	var both, onlyHost, onlyContainer, missing UsageResources
	both.setMemory(host, 64<<20, true)
	require.Equal(t, "host", both.MemorySource)
	require.EqualValues(t, 3072, *both.MemoryUsedMB)
	require.EqualValues(t, 8192, *both.MemoryTotalMB)
	require.Equal(t, 37.5, *both.MemoryUsagePercent)
	require.EqualValues(t, 64, *both.ContainerMemoryMB)

	onlyHost.setMemory(host, 0, false)
	require.Nil(t, onlyHost.ContainerMemoryMB)
	onlyContainer.setMemory(nil, 0, true)
	require.Zero(t, *onlyContainer.ContainerMemoryMB)
	require.Empty(t, onlyContainer.MemorySource)
	require.Nil(t, onlyContainer.MemoryUsedMB)
	require.Nil(t, onlyContainer.MemoryTotalMB)
	require.Nil(t, onlyContainer.MemoryUsagePercent)
	missing.setMemory(nil, 0, false)
	require.Zero(t, missing)
}

func TestUsageResourcesCPUIntervals(t *testing.T) {
	prev := cpu.TimesStat{Idle: 100, User: 50}
	cur := cpu.TimesStat{Idle: 105, Iowait: 1, User: 52, Guest: 1}
	var host, container, reset UsageResources
	host.setCPU(nil, prev, cur)
	require.Equal(t, "host", host.CPUSource)
	require.Equal(t, 25.0, *host.CPUUsagePercent)
	zero := 0.0
	container.setCPU(&zero, prev, cur)
	require.Equal(t, "cgroup", container.CPUSource)
	require.Zero(t, *container.CPUUsagePercent)
	reset.setCPU(nil, cur, prev)
	require.Nil(t, reset.CPUUsagePercent)
	require.Empty(t, reset.CPUSource)
}

func TestUsageResourcesSharedSnapshot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var sampler UsageResourceSampler
		start := time.Now()
		first := sampler.Snapshot()
		require.Equal(t, start, time.Now(), "cold request must not sleep for a CPU interval")
		require.Nil(t, first.CPUUsagePercent)
		time.Sleep(999 * time.Millisecond)
		require.Equal(t, first, sampler.Snapshot())
		time.Sleep(time.Millisecond)

		var wg sync.WaitGroup
		var results [32]UsageResources
		for i := range results {
			wg.Go(func() { results[i] = sampler.Snapshot() })
		}
		wg.Wait()
		require.Equal(t, first.CreatedAt.Add(time.Second), results[0].CreatedAt)
		for _, result := range results[1:] {
			require.Equal(t, results[0], result)
			require.Same(t, results[0].MemoryUsedMB, result.MemoryUsedMB)
		}

		time.Sleep(3 * time.Minute)
		afterIdle := sampler.Snapshot()
		require.Nil(t, afterIdle.CPUUsagePercent)
		require.Empty(t, afterIdle.CPUSource)
	})
}
