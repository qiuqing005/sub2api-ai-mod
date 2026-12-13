package service

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/usagestats"
	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func testReportCache(t *testing.T) (*miniredis.Miniredis, *keyReportCache) {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr(), MaxRetries: -1})
	t.Cleanup(func() { _ = rdb.Close() })
	cfg := &config.Config{Dashboard: config.DashboardCacheConfig{Enabled: true, KeyPrefix: "qa", StatsFreshTTLSeconds: 8}}
	return mr, ProvideUsageService(nil, nil, nil, nil, rdb, cfg).reports
}

func TestKeyReportScopeTTLAndRecovery(t *testing.T) {
	mr, cache := testReportCache(t)
	ctx := context.Background()
	from := time.Date(2026, 11, 18, 0, 0, 0, 0, time.UTC)
	to := from.AddDate(0, 0, 1)
	keys := []string{
		reportKey("daily", 1, 2, from, to), reportKey("daily", 2, 2, from, to),
		reportKey("daily", 1, 3, from, to), reportKey("models", 1, 2, from, to),
		reportKey("daily", 1, 2, from.Add(time.Nanosecond), to),
		reportKey("daily", 1, 2, from, to.Add(time.Nanosecond)),
		reportKey("daily", 1, 2, from.In(time.FixedZone("other", 0)), to),
		reportKey("summary", 1, 2, from, time.Time{}), reportKey("summary", 1, 2, to, time.Time{}),
	}
	calls := 0
	load := func(context.Context) ([]int, error) { calls++; return []int{calls}, nil }
	for i, key := range keys {
		rows, err := readKeyReport(ctx, cache, key, load)
		require.NoError(t, err)
		require.Equal(t, []int{i + 1}, rows)
		rows[0] = -1
	}
	for i, key := range keys {
		rows, err := readKeyReport(ctx, cache, key, load)
		require.NoError(t, err)
		require.Equal(t, []int{i + 1}, rows)
	}
	require.Equal(t, len(keys), calls)
	mr.FastForward(cache.ttl)
	_, err := readKeyReport(ctx, cache, keys[0], load)
	require.NoError(t, err)
	require.Equal(t, len(keys)+1, calls)
	mr.Set(mr.Keys()[0], "corrupt")
	_, err = readKeyReport(ctx, cache, keys[0], load)
	require.NoError(t, err)
	require.Equal(t, len(keys)+2, calls)
	mr.SetError("ERR unavailable")
	for range 2 {
		_, err = readKeyReport(ctx, cache, keys[0], load)
		require.NoError(t, err)
	}
	require.Equal(t, len(keys)+4, calls)
	mr.SetError("")
	cache.retry.Store(0)
	rows, err := readKeyReport(ctx, cache, keys[0], load)
	require.NoError(t, err)
	require.Equal(t, []int{len(keys) + 2}, rows)
	_, err = readKeyReport(ctx, cache, "query-error", func(context.Context) ([]int, error) { return nil, errors.New("db unavailable") })
	require.Error(t, err)
	_, err = readKeyReport(ctx, cache, "query-error", load)
	require.NoError(t, err)
}

type reportWaiter struct {
	context.Context
	once  sync.Once
	ready chan struct{}
}

func (w *reportWaiter) Done() <-chan struct{} {
	w.once.Do(func() { w.ready <- struct{}{} })
	return w.Context.Done()
}

func TestKeyReportSharedLoadSurvivesCallerCancellation(t *testing.T) {
	_, cache := testReportCache(t)
	block := make(chan struct{})
	release := sync.OnceFunc(func() { close(block) })
	defer release()
	var calls atomic.Int64
	load := func(ctx context.Context) ([]int, error) {
		calls.Add(1)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-block:
			return []int{42}, nil
		}
	}
	const n = 64
	ready := make(chan struct{}, n)
	first, cancel := context.WithCancel(context.Background())
	defer cancel()
	firstErr := make(chan error, 1)
	go func() {
		_, err := readKeyReport(&reportWaiter{Context: first, ready: ready}, cache, "same", load)
		firstErr <- err
	}()
	<-ready
	results := make(chan []int, n)
	for range n {
		go func() {
			rows, _ := readKeyReport(&reportWaiter{Context: context.Background(), ready: ready}, cache, "same", load)
			results <- rows
		}()
	}
	for range n {
		<-ready
	}
	cancel()
	require.ErrorIs(t, <-firstErr, context.Canceled)
	release()
	for range n {
		rows := <-results
		require.Equal(t, []int{42}, rows)
		rows[0] = 100
	}
	require.EqualValues(t, 1, calls.Load())
}

type reportModelCalls struct {
	UsageLogRepository
	ranges [][2]time.Time
}

func (r *reportModelCalls) GetModelStatsWithFilters(_ context.Context, from, to time.Time, userID, keyID, _, _ int64, _ *int16, _ *bool, _ *int8) ([]usagestats.ModelStat, error) {
	r.ranges = append(r.ranges, [2]time.Time{from, to})
	return []usagestats.ModelStat{{Requests: userID + keyID}}, nil
}

func TestKeyReportRollingRangeDoesNotAliasExplicitInstants(t *testing.T) {
	_, cache := testReportCache(t)
	repo := &reportModelCalls{}
	svc := &UsageService{usageRepo: repo, reports: cache}
	end := time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)
	start := end.AddDate(0, 0, -30)
	for _, call := range []struct {
		delta   time.Duration
		rolling bool
	}{
		{0, true}, {time.Millisecond, true}, {0, false}, {time.Millisecond, false}, {time.Millisecond, false}, {cache.ttl, true},
	} {
		rows, err := svc.GetAPIKeyModelStats(context.Background(), 2, 5, start.Add(call.delta), end.Add(call.delta), call.rolling)
		require.NoError(t, err)
		require.EqualValues(t, 7, rows[0].Requests)
	}
	require.Equal(t, [][2]time.Time{{start, end}, {start, end}, {start.Add(time.Millisecond), end.Add(time.Millisecond)}, {start.Add(cache.ttl), end.Add(cache.ttl)}}, repo.ranges)
}
