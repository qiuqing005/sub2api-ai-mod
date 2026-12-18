package repository

import (
	"context"
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestUsageInflightCountMatchesLiveFilteredPages(t *testing.T) {
	ctx := t.Context()
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	store := NewUsageInflightCache(client)
	now := time.Now()
	row := service.UsageInflightSnapshot{
		UserID: 1, RequestID: "id", APIKeyID: 5, GroupID: 8, AccountID: 11, Model: "m", Stream: true,
		StartedAt: now.Add(-time.Hour), UpdatedAt: now, Email: "not-in-filter", AccountName: "private",
	}
	// Cross a script batch boundary and reuse the same request ID for different owners.
	for i := 1; i <= 35; i++ {
		row.UserID = int64(i)
		require.NoError(t, store.Save(ctx, row))
	}
	row.UserID = 1
	row.WebSocket = true
	require.NoError(t, store.Save(ctx, row))
	row.RequestID = "silent"
	row.UpdatedAt = now.Add(-2 * time.Minute)
	require.NoError(t, store.Save(ctx, row))
	row.UserID, row.RequestID, row.UpdatedAt = 2, "sync", now
	row.WebSocket, row.Stream = false, false
	require.NoError(t, store.Save(ctx, row))

	f := service.UsageInflightFilter{APIKeyID: 5, GroupID: 8, AccountID: 11, Model: "m", RequestID: "client:id", RequestType: "stream"}
	check := func(owner int64, filter service.UsageInflightFilter, want int) {
		t.Helper()
		total, err := store.Count(ctx, owner, filter)
		require.NoError(t, err)
		require.Equal(t, want, total)
	}
	all := service.UsageInflightFilter{}
	check(0, all, 36)
	check(1, all, 1)
	check(0, f, 34)
	check(1, f, 0)
	check(2, f, 1)
	f.RequestType = "ws_v2"
	check(1, f, 1)
	f.GroupID = 9
	check(1, f, 0)
	check(2, service.UsageInflightFilter{RequestType: "sync"}, 1)
	check(99, all, 0)

	// Counting must use the slim index, even when the full snapshot cannot be decoded.
	server.HSet(usageInflightHashKey(2), row.RequestID, "not-json")
	check(2, service.UsageInflightFilter{RequestType: "sync"}, 1)
	require.NoError(t, store.Delete(ctx, 2, row.RequestID))
	require.NoError(t, store.Save(ctx, row))
	check(2, all, 1)
	rows, err := store.ListAll(ctx)
	require.NoError(t, err)
	require.Len(t, rows, 35)
	check(0, all, len(rows))
	require.Equal(t, 1, int(client.ZCard(ctx, usageInflightKeys(1)[1]).Val()))
}

func TestUsageInflightCountDuringRollingUpgrade(t *testing.T) {
	ctx := t.Context()
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	store := NewUsageInflightCache(client)
	now := time.Now()
	row := service.UsageInflightSnapshot{UserID: 1, RequestID: "new", Model: "m1", StartedAt: now}
	require.NoError(t, store.Save(ctx, row))
	for _, id := range []string{"old", "stale"} {
		row.RequestID, row.Model = id, "m2"
		if id == "stale" {
			row.StartedAt = now.Add(-2 * time.Minute)
		}
		raw, err := json.Marshal(row)
		require.NoError(t, err)
		server.HSet(usageInflightHashKey(1), id, string(raw))
	}
	for _, owner := range []int64{0, 1} {
		n, err := store.Count(ctx, owner, service.UsageInflightFilter{})
		require.NoError(t, err)
		require.Equal(t, 2, n)
		n, err = store.Count(ctx, owner, service.UsageInflightFilter{Model: "m2"})
		require.NoError(t, err)
		require.Equal(t, 1, n)
	}
	require.EqualValues(t, 1, client.ZCard(ctx, usageInflightKeys(1)[1]).Val())
	require.EqualValues(t, 3, client.HLen(ctx, usageInflightHashKey(1)).Val())
}

func TestUsageInflightCountFailsClosedOnMissingIndex(t *testing.T) {
	ctx := t.Context()
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	store := NewUsageInflightCache(client)
	row := service.UsageInflightSnapshot{UserID: 8, RequestID: "id", Model: "m", StartedAt: time.Now()}
	server.HSet(usageInflightHashKey(row.UserID), row.RequestID, "legacy")
	_, err := server.SAdd(usageInflightUsersKey, strconv.FormatInt(row.UserID, 10))
	require.NoError(t, err)
	_, err = store.Count(ctx, 0, service.UsageInflightFilter{})
	require.Error(t, err)
	require.NoError(t, store.Save(ctx, row))
	n, err := store.Count(ctx, row.UserID, service.UsageInflightFilter{})
	require.NoError(t, err)
	require.Equal(t, 1, n)
	server.Del(usageInflightKeys(row.UserID)[2])
	_, err = store.Count(ctx, row.UserID, service.UsageInflightFilter{Model: "m"})
	require.Error(t, err)
}

func TestUsageInflightPrunePreservesNewHeartbeatAndRejectsForeignRows(t *testing.T) {
	ctx := context.Background()
	server := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	store := NewUsageInflightCache(rdb)
	snap := service.UsageInflightSnapshot{UserID: 8, RequestID: "r", StartedAt: time.Now()}
	if err := store.Save(ctx, snap); err != nil {
		t.Fatal(err)
	}
	key := usageInflightHashKey(8)
	stale, err := rdb.HGet(ctx, key, "r").Result()
	if err != nil {
		t.Fatal(err)
	}
	snap.UpdatedAt = time.Now()
	if err := store.Save(ctx, snap); err != nil {
		t.Fatal(err)
	}
	if err := inflightPrune.Run(ctx, rdb, usageInflightKeys(8), 8, "r", stale).Err(); err != nil {
		t.Fatal(err)
	}
	snap.UserID, snap.RequestID = 100, "foreign"
	snap.ExpiresAtMs = time.Now().Add(time.Minute).UnixMilli()
	foreign, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	if err := rdb.HSet(ctx, key, "foreign", foreign).Err(); err != nil {
		t.Fatal(err)
	}
	rows, err := store.ListUser(ctx, 8)
	if err != nil || len(rows) != 1 || rows[0].RequestID != "r" || rows[0].UserID != 8 {
		t.Fatalf("wrong user or lost fresh heartbeat: %+v, %v", rows, err)
	}
	rows, err = store.ListAll(ctx)
	if err != nil || len(rows) != 1 || rows[0].UserID != 8 {
		t.Fatalf("unexpected global index after pruning: %+v, %v", rows, err)
	}
}

func TestUsageInflightCacheRoundTrip(t *testing.T) {
	server := miniredis.RunT(t)
	cache := NewUsageInflightCache(redis.NewClient(&redis.Options{Addr: server.Addr()}))
	ctx := context.Background()
	first := 40
	snap := service.UsageInflightSnapshot{
		RequestID: "req-1", UserID: 9, APIKeyID: 3, Model: "deepseek-v4",
		StartedAt: time.Now().Add(-time.Second), FirstTokenMs: &first,
		InputTokens: 12, OutputTokens: 4, ReservedAmount: 1.25, Email: "a@b.c",
	}
	if err := cache.Save(ctx, snap); err != nil {
		t.Fatal(err)
	}
	rows, err := cache.ListUser(ctx, 9)
	if err != nil || len(rows) != 1 || rows[0].ReservedAmount != 1.25 || rows[0].FirstTokenMs == nil || *rows[0].FirstTokenMs != 40 {
		t.Fatalf("rows=%+v err=%v", rows, err)
	}
	all, err := cache.ListAll(ctx)
	if err != nil || len(all) != 1 {
		t.Fatalf("all=%+v err=%v", all, err)
	}
	if err := cache.Delete(ctx, 9, "req-1"); err != nil {
		t.Fatal(err)
	}
	rows, err = cache.ListUser(ctx, 9)
	if err != nil || len(rows) != 0 {
		t.Fatalf("after delete rows=%+v err=%v", rows, err)
	}
	if err := cache.Save(ctx, snap); err != nil {
		t.Fatal(err)
	}
	rows, _ = cache.ListUser(ctx, 9)
	if len(rows) != 0 {
		t.Fatalf("tombstone should block rewrite, got %+v", rows)
	}
}
