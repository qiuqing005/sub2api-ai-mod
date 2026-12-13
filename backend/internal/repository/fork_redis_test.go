//go:build linux && unit

package repository

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/usagestats"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

type fixtureModelReports struct {
	service.UsageLogRepository
	loads atomic.Int64
}

func (r *fixtureModelReports) GetModelStatsWithFilters(_ context.Context, _, _ time.Time, user, _, _, _ int64, _ *int16, _ *bool, _ *int8) ([]usagestats.ModelStat, error) {
	r.loads.Add(1)
	return []usagestats.ModelStat{{Requests: user}}, nil
}

func TestForkRedis(t *testing.T) {
	bin := os.Getenv("SUB2API_QA_REDIS_BIN")
	if bin == "" {
		t.Skip("requires a disposable local redis-server binary")
	}
	require.True(t, filepath.IsAbs(bin))
	dir := t.TempDir()
	sock := filepath.Join(dir, "cache.sock")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	client := redis.NewClient(&redis.Options{Network: "unix", Addr: sock, MaxRetries: -1, DialTimeout: 200 * time.Millisecond})
	t.Cleanup(func() { _ = client.Close() })
	start := func() func() {
		cmd := exec.Command(bin, "--port", "0", "--dir", dir, "--unixsocket", sock, "--unixsocketperm", "700",
			"--save", "", "--appendonly", "no", "--daemonize", "no")
		require.NoError(t, cmd.Start())
		stop := sync.OnceFunc(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
		t.Cleanup(stop)
		require.Eventually(t, func() bool { return client.Ping(ctx).Err() == nil }, 5*time.Second, 20*time.Millisecond)
		return stop
	}
	stop := start()
	store := NewUsageInflightCache(client)
	now := time.Now()
	row := service.UsageInflightSnapshot{UserID: 42, RequestID: "local-stream", StartedAt: now}
	other := service.UsageInflightSnapshot{UserID: 43, RequestID: "other-stream", StartedAt: now}
	require.NoError(t, store.Save(ctx, row))
	require.NoError(t, store.Save(ctx, other))
	rows, err := store.ListUser(ctx, row.UserID)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, row.RequestID, rows[0].RequestID)
	all, err := store.ListAll(ctx)
	require.NoError(t, err)
	require.Len(t, all, 2)
	ttl, err := client.PTTL(ctx, usageInflightHashKey(row.UserID)).Result()
	require.NoError(t, err)
	require.InDelta(t, time.Hour.Milliseconds(), ttl.Milliseconds(), 1000)
	errs := make(chan error, 32)
	var wg sync.WaitGroup
	for i := range 32 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if i%2 == 0 {
				errs <- store.Save(ctx, row)
			} else {
				errs <- store.Delete(ctx, row.UserID, row.RequestID)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		require.NoError(t, e)
	}
	all, err = store.ListAll(ctx)
	require.NoError(t, err)
	require.Len(t, all, 1)
	require.Equal(t, other.RequestID, all[0].RequestID)
	// Expire one actual hash to exercise automatic Redis expiration and global
	// membership pruning, without shortening the production heartbeat lease.
	require.NoError(t, client.PExpire(ctx, usageInflightHashKey(other.UserID), 30*time.Millisecond).Err())
	require.Eventually(t, func() bool { rows, e := store.ListAll(ctx); return e == nil && len(rows) == 0 }, time.Second, 10*time.Millisecond)
	require.Zero(t, client.SCard(ctx, usageInflightUsersKey).Val())

	repo := &fixtureModelReports{}
	svc := service.ProvideUsageService(repo, nil, nil, nil, client, &config.Config{Dashboard: config.DashboardCacheConfig{Enabled: true, StatsFreshTTLSeconds: 1}})
	fetch := func(user int64) {
		stats, err := svc.GetAPIKeyModelStats(ctx, user, 3, now.Add(-time.Hour), now, false)
		require.NoError(t, err)
		require.Len(t, stats, 1)
		require.EqualValues(t, user, stats[0].Requests)
	}
	fetch(1)
	fetch(1)
	fetch(2)
	require.EqualValues(t, 2, repo.loads.Load())
	require.Eventually(t, func() bool { fetch(1); return repo.loads.Load() == 3 }, 2*time.Second, 20*time.Millisecond)
	stop()
	before := time.Now()
	fetch(1)
	require.EqualValues(t, 4, repo.loads.Load(), "offline reports must use the database")
	require.Less(t, time.Since(before), time.Second)
	rows, err = store.ListUser(ctx, row.UserID)
	require.Error(t, err)
	require.Empty(t, rows)
	start()
	// Once backoff elapses, the first report is stored again and the next hit
	// should not read the database. The production service is not recreated.
	require.Eventually(t, func() bool { fetch(2); n := repo.loads.Load(); fetch(2); return n == repo.loads.Load() }, 3*time.Second, 50*time.Millisecond)
	require.NoError(t, store.Save(ctx, other))
	all, err = store.ListAll(ctx)
	require.NoError(t, err)
	require.Len(t, all, 1)
}
