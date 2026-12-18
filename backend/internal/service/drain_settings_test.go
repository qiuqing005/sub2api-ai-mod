//go:build unit

package service

import (
	"context"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

func TestNonStreamDrainSettingsStartupAndIsolation(t *testing.T) {
	ctx := context.Background()
	cfg := &config.Config{}
	cfg.Gateway.NonStreamClientDisconnectTimeout = 120
	repo := &authSourceDefaultsRepoStub{values: map[string]string{drainSettingsKey: `{"timeout_seconds":0,"max_concurrent":2}`}}
	first := NewSettingService(repo, cfg)
	require.NoError(t, first.loadMemorySettings(ctx))
	require.Equal(t, NonStreamDrainSettings{MaxConcurrent: 2}, first.CurrentNonStreamDrainSettings(90))
	repo.values[drainSettingsKey] = `{"timeout_seconds":20}`
	second := NewSettingService(repo, cfg)
	require.NoError(t, second.loadMemorySettings(ctx))
	require.Equal(t, NonStreamDrainSettings{TimeoutSeconds: 120}, second.CurrentNonStreamDrainSettings(90))
	require.Equal(t, NonStreamDrainSettings{TimeoutSeconds: 90}, (*SettingService)(nil).CurrentNonStreamDrainSettings(90))
	next := NonStreamDrainSettings{TimeoutSeconds: 3600, MaxConcurrent: 100000}
	require.NoError(t, first.UpdateSettings(ctx, &SystemSettings{NonStreamDrainSettings: &next}))
	require.Equal(t, next, first.CurrentNonStreamDrainSettings(0))
	require.Equal(t, 120, second.CurrentNonStreamDrainSettings(0).TimeoutSeconds)
	restarted := NewSettingService(repo, cfg)
	require.NoError(t, restarted.loadMemorySettings(ctx))
	require.Equal(t, next, restarted.CurrentNonStreamDrainSettings(0))
}
