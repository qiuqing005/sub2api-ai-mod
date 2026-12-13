package repository

import (
	"context"
	"fmt"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func claudeSizeRedisFixture(t *testing.T) (*miniredis.Miniredis, *redis.Client, service.ClaudeSizeRecoveryCache) {
	t.Helper()
	m := miniredis.RunT(t)
	c := redis.NewClient(&redis.Options{Addr: m.Addr(), MaxRetries: -1})
	t.Cleanup(func() { _ = c.Close() })
	return m, c, NewGatewayCache(c).(service.ClaudeSizeRecoveryCache)
}
func TestClaudeSizeCacheCheckpointOrderExpiryAndBounds(t *testing.T) {
	m, c, cache := claudeSizeRedisFixture(t)
	ctx := context.Background()
	scope := strings.Repeat("a", 64)
	newer := &service.ClaudeSizeCheckpoint{Count: 2, PrefixHash: strings.Repeat("f", 64), Excerpt: "accepted", StartedAt: time.Now().UnixMicro()}
	require.NoError(t, cache.PutClaudeSizeCheckpoint(ctx, scope, newer))
	older := *newer
	older.StartedAt--
	older.Excerpt = "stale"
	require.NoError(t, cache.PutClaudeSizeCheckpoint(ctx, scope, &older))
	got, err := cache.GetClaudeSizeCheckpoint(ctx, scope)
	require.NoError(t, err)
	require.Equal(t, newer, got)
	tooLarge := *newer
	tooLarge.Excerpt = strings.Repeat("A", 8193)
	require.Error(t, cache.PutClaudeSizeCheckpoint(ctx, scope, &tooLarge))
	require.Error(t, cache.PutClaudeSizeCheckpoint(ctx, "bad", newer))
	require.NoError(t, c.Set(ctx, "billing:unrelated", "keep", time.Hour).Err())
	m.FastForward(service.ClaudeSizeCheckpointTTL + time.Second)
	_, err = cache.GetClaudeSizeCheckpoint(ctx, scope)
	require.ErrorIs(t, err, redis.Nil)
	require.Equal(t, "keep", c.Get(ctx, "billing:unrelated").Val())
}
func TestClaudeSizeCacheNoticeAtomicIsolationAndExpiry(t *testing.T) {
	m, _, cache := claudeSizeRedisFixture(t)
	ctx := context.Background()
	scope := strings.Repeat("a", 64)
	request := strings.Repeat("b", 64)
	checkpoint := &service.ClaudeSizeCheckpoint{Count: 2, PrefixHash: strings.Repeat("f", 64), Excerpt: "accepted", StartedAt: time.Now().UnixMicro()}
	require.NoError(t, cache.PutClaudeSizeCheckpoint(ctx, scope, checkpoint))
	var won atomic.Int32
	var failures atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ok, err := cache.ClaimClaudeSizeNotice(ctx, scope, request, checkpoint, 40_000_000)
			if err != nil {
				failures.Add(1)
			}
			if ok {
				won.Add(1)
			}
		}()
	}
	wg.Wait()
	require.Zero(t, failures.Load())
	require.Equal(t, int32(1), won.Load())
	m.FastForward(5*time.Minute + time.Second)
	ok, err := cache.ClaimClaudeSizeNotice(ctx, scope, request, checkpoint, 40_000_000)
	require.NoError(t, err)
	require.False(t, ok, "request marker survives cooldown")
	ok, err = cache.ClaimClaudeSizeNotice(ctx, scope, strings.Repeat("c", 64), checkpoint, 40_000_000)
	require.NoError(t, err)
	require.False(t, ok, "a changed request must not replay the notice after five minutes")
	require.NoError(t, cache.PutClaudeSizeCheckpoint(ctx, strings.Repeat("d", 64), checkpoint))
	ok, err = cache.ClaimClaudeSizeNotice(ctx, strings.Repeat("d", 64), strings.Repeat("e", 64), checkpoint, 40_000_000)
	require.NoError(t, err)
	require.True(t, ok, "isolated session")
	m.FastForward(service.ClaudeSizeRejectionTTL + time.Second)
	ok, err = cache.ClaimClaudeSizeNotice(ctx, scope, request, checkpoint, 40_000_000)
	require.NoError(t, err)
	require.False(t, ok, "request-marker expiry must not rearm an unresolved conversation")
}
func TestClaudeSizeCacheGlobalBudgetAndNoBillingEviction(t *testing.T) {
	_, c, cache := claudeSizeRedisFixture(t)
	ctx := context.Background()
	require.NoError(t, c.Set(ctx, "billing:keep", "keep", time.Hour).Err())
	entries := make([]redis.Z, claudeSizeCacheMaxKeys)
	for i := range entries {
		entries[i] = redis.Z{Score: float64(time.Now().Add(time.Hour).UnixMilli()), Member: fmt.Sprintf("budget-%d", i)}
	}
	require.NoError(t, c.ZAdd(ctx, claudeSizeCacheIndex, entries...).Err())
	key := strings.Repeat("e", 64)
	require.NoError(t, cache.PutClaudeSizeRejection(ctx, key, &service.ClaudeRequestSizeError{Kind: "context"}))
	_, err := cache.GetClaudeSizeRejection(ctx, key)
	require.ErrorIs(t, err, redis.Nil)
	checkpoint := &service.ClaudeSizeCheckpoint{Count: 2, PrefixHash: strings.Repeat("a", 64), Excerpt: "accepted", StartedAt: time.Now().UnixMicro()}
	ok, err := cache.ClaimClaudeSizeNotice(ctx, strings.Repeat("f", 64), key, checkpoint, 40_000_000)
	require.NoError(t, err)
	require.False(t, ok)
	require.Equal(t, "keep", c.Get(ctx, "billing:keep").Val())
	require.EqualValues(t, claudeSizeCacheMaxKeys, c.ZCard(ctx, claudeSizeCacheIndex).Val())
}

func TestClaudeSizeCacheNoticeWaitsForReducedSuccessfulContext(t *testing.T) {
	for _, scenario := range []string{"same-history", "not-smaller", "unknown-size", "already-in-flight", "reduced"} {
		t.Run(scenario, func(t *testing.T) {
			_, _, cache := claudeSizeRedisFixture(t)
			ctx := context.Background()
			scope, digest := strings.Repeat("a", 64), strings.Repeat("b", 64)
			accepted := &service.ClaudeSizeCheckpoint{Count: 2, PrefixHash: strings.Repeat("f", 64),
				Excerpt: "accepted", RequestBytes: 100, StartedAt: time.Now().Add(-time.Second).UnixMicro()}
			require.NoError(t, cache.PutClaudeSizeCheckpoint(ctx, scope, accepted))
			won, err := cache.ClaimClaudeSizeNotice(ctx, scope, digest, accepted, 1000)
			require.NoError(t, err)
			require.True(t, won)
			pending, err := cache.GetClaudeSizeCheckpoint(ctx, scope)
			require.NoError(t, err)
			require.Equal(t, accepted.StartedAt, pending.StartedAt, "notice state preserves exact microsecond ordering")
			require.Positive(t, pending.NoticeAt)
			next := &service.ClaudeSizeCheckpoint{Count: 1, PrefixHash: strings.Repeat("e", 64),
				Excerpt: "summary", RequestBytes: 80, StartedAt: pending.NoticeAt + 1}
			switch scenario {
			case "same-history":
				next.PrefixHash = accepted.PrefixHash
			case "not-smaller":
				next.RequestBytes = 1000
			case "unknown-size":
				next.RequestBytes = 0
			case "already-in-flight":
				next.StartedAt = accepted.StartedAt + 1
			}
			require.NoError(t, cache.PutClaudeSizeCheckpoint(ctx, scope, next))
			stored, err := cache.GetClaudeSizeCheckpoint(ctx, scope)
			require.NoError(t, err)
			require.Equal(t, next.StartedAt, stored.StartedAt)
			require.Equal(t, scenario != "reduced", stored.NoticeAt > 0)
			won, err = cache.ClaimClaudeSizeNotice(ctx, scope, digest, stored, 2000)
			require.NoError(t, err)
			require.False(t, won, "the original rejected request never gets another notice")
			won, err = cache.ClaimClaudeSizeNotice(ctx, scope, strings.Repeat("c", 64), stored, 2000)
			require.NoError(t, err)
			require.Equal(t, scenario == "reduced", won)
		})
	}
}

func TestClaudeSizeCacheNoticeCannotUseExpiredOrReplacedCheckpoint(t *testing.T) {
	m, _, cache := claudeSizeRedisFixture(t)
	ctx := context.Background()
	scope, digest := strings.Repeat("a", 64), strings.Repeat("b", 64)
	old := &service.ClaudeSizeCheckpoint{Count: 2, PrefixHash: strings.Repeat("f", 64),
		Excerpt: "old", RequestBytes: 100, StartedAt: time.Now().UnixMicro()}
	require.NoError(t, cache.PutClaudeSizeCheckpoint(ctx, scope, old))
	newer := *old
	newer.StartedAt++
	newer.PrefixHash = strings.Repeat("e", 64)
	require.NoError(t, cache.PutClaudeSizeCheckpoint(ctx, scope, &newer))
	won, err := cache.ClaimClaudeSizeNotice(ctx, scope, digest, old, 1000)
	require.NoError(t, err)
	require.False(t, won, "a late failure must not consume a newer accepted context")
	m.FastForward(service.ClaudeSizeCheckpointTTL + time.Second)
	won, err = cache.ClaimClaudeSizeNotice(ctx, scope, digest, &newer, 1000)
	require.NoError(t, err)
	require.False(t, won, "expired context cannot generate another recovery notice")
	require.NoError(t, cache.PutClaudeSizeCheckpoint(ctx, scope, &newer))
	won, err = cache.ClaimClaudeSizeNotice(ctx, scope, digest, &newer, 1000)
	require.NoError(t, err)
	require.True(t, won, "a new accepted context may start a new recovery cycle")
}

func TestClaudeSizeCacheChangedRequestsShareOneNotice(t *testing.T) {
	_, _, cache := claudeSizeRedisFixture(t)
	ctx := context.Background()
	scope := strings.Repeat("a", 64)
	checkpoint := &service.ClaudeSizeCheckpoint{Count: 1, PrefixHash: strings.Repeat("f", 64),
		Excerpt: "accepted", StartedAt: time.Now().UnixMicro()}
	require.NoError(t, cache.PutClaudeSizeCheckpoint(ctx, scope, checkpoint))
	var wins, failures atomic.Int32
	var done sync.WaitGroup
	for i := range 24 {
		done.Add(1)
		go func() {
			defer done.Done()
			won, err := cache.ClaimClaudeSizeNotice(ctx, scope, fmt.Sprintf("%064x", i), checkpoint, 1000)
			if err != nil {
				failures.Add(1)
			}
			if won {
				wins.Add(1)
			}
		}()
	}
	done.Wait()
	require.Zero(t, failures.Load())
	require.EqualValues(t, 1, wins.Load())
}

func TestClaudeSizeCacheSlowRedisDoesNotInheritLongSocketTimeout(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	done := make(chan struct{})
	stop := make(chan struct{})
	go func() {
		defer close(done)
		conn, err := listener.Accept()
		if err == nil {
			defer conn.Close()
			<-stop
		}
	}()
	t.Cleanup(func() { close(stop); _ = listener.Close(); <-done })
	client := redis.NewClient(&redis.Options{Addr: listener.Addr().String(), MaxRetries: -1, ReadTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second})
	t.Cleanup(func() { _ = client.Close() })
	cache := NewGatewayCache(client).(service.ClaudeSizeRecoveryCache)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	started := time.Now()
	_, err = cache.GetClaudeSizeCheckpoint(ctx, strings.Repeat("a", 64))
	require.Error(t, err)
	require.Less(t, time.Since(started), 500*time.Millisecond, "optional cache must not wait for the shared five-second Redis socket timeout")
}
