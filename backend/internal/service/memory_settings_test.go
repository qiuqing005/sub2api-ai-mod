//go:build unit

package service

import (
	"context"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/stretchr/testify/require"
)

type memoryWriteFailure struct{ SettingRepository }

func (memoryWriteFailure) SetMultiple(context.Context, map[string]string) error {
	return context.DeadlineExceeded
}

func TestMemorySettingsRoundTrip(t *testing.T) {
	ctx := context.Background()
	repo := &authSourceDefaultsRepoStub{values: map[string]string{}}
	s := NewSettingService(repo, &config.Config{})
	require.NoError(t, s.loadMemorySettings(ctx))
	b := s.GatewayBodyBudget(1987 << 20)
	require.Same(t, b, s.GatewayBodyBudget(0))
	require.EqualValues(t, 1987<<20, s.MemoryStats().LimitBytes)
	m := defaultMemorySettings()
	t.Cleanup(func() {
		s.memory.mu.Lock()
		defer s.memory.mu.Unlock()
		s.memory.applyLocked(defaultMemorySettings())
	})
	require.Equal(t, &m, parseMemorySettings(`{"budget_mode":"off"}`))
	m.BudgetMode, m.BudgetMiB, m.AllowOverflow = "custom", 3072, true
	store := func() error { return s.UpdateSettings(ctx, &SystemSettings{MemorySettings: &m}) }
	require.NoError(t, store())
	require.Equal(t, &m, parseMemorySettings(repo.values[memorySettingsKey]))
	c, done := httputil.WithRequestBodyMemoryBudget(ctx, b)
	defer done()
	require.NoError(t, httputil.ReserveRequestBodyMemory(c, 3072<<20))
	require.ErrorIs(t, httputil.ReserveRequestBodyMemory(c, 1), httputil.ErrRequestBodyMemoryBudget)
	require.EqualValues(t, 3072<<20, s.MemoryStats().UsedBytes)
	require.NoError(t, s.UpdateSettings(ctx, &SystemSettings{}))
	require.NotContains(t, repo.updates, memorySettingsKey)
	m.BudgetMode = "off"
	s.settingRepo = memoryWriteFailure{repo}
	require.ErrorIs(t, store(), context.DeadlineExceeded)
	require.EqualValues(t, 3072<<20, s.MemoryStats().LimitBytes)
	s.settingRepo = repo
	require.NoError(t, store())
	require.Zero(t, s.MemoryStats().LimitBytes)
	restarted := NewSettingService(repo, &config.Config{})
	require.NoError(t, restarted.loadMemorySettings(ctx))
	restarted.GatewayBodyBudget(1987 << 20)
	require.Zero(t, restarted.MemoryStats().LimitBytes)
	m.BudgetMode = "auto"
	require.NoError(t, store())
	require.EqualValues(t, 1987<<20, s.MemoryStats().LimitBytes)
	require.EqualValues(t, 3072<<20, s.MemoryStats().UsedBytes)
	done()
	require.Zero(t, s.MemoryStats().UsedBytes)
	for _, invalid := range []struct {
		mode string
		size int64
	}{
		{"custom", 0}, {"invalid", 4}, {"off", -1}, {"auto", 1<<20 + 1},
	} {
		m.BudgetMode, m.DiskMiB = invalid.mode, invalid.size
		require.Error(t, store())
		require.EqualValues(t, 1987<<20, s.MemoryStats().LimitBytes)
	}
}
