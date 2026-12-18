//go:build unit

package repository

import (
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestInflightAdminIndexBoundedRead(t *testing.T) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	now := time.Now()
	for uid := int64(1); uid <= 4*usageInflightUserCap; uid++ {
		_, err := server.SAdd(usageInflightUsersKey, strconv.FormatInt(uid, 10))
		require.NoError(t, err)
		payload, err := json.Marshal(service.UsageInflightSnapshot{UserID: uid, RequestID: "r", StartedAt: now})
		require.NoError(t, err)
		server.HSet(usageInflightHashKey(uid), "r", string(payload))
	}
	commands := &schedulerCacheCommandRecorder{}
	client.AddHook(commands)
	store := NewUsageInflightCache(client)
	rows, err := store.ListAll(t.Context())
	require.NoError(t, err)
	require.Len(t, rows, usageInflightUserCap)
	require.Zero(t, commands.countPrefix("smembers "+usageInflightUsersKey), "all users crossed the wire before applying the cap")
	again, err := store.ListAll(t.Context())
	require.NoError(t, err)
	require.ElementsMatch(t, rows, again)
}

func TestUsageInflightCountBeyondFirstBatch(t *testing.T) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	ctx := t.Context()
	store := NewUsageInflightCache(client)
	const owners = usageInflightUserCap + 5
	now := time.Now()
	for uid := 1; uid <= owners; uid++ {
		uidText := strconv.Itoa(uid)
		row := service.UsageInflightSnapshot{UserID: int64(uid), RequestID: "r", Model: "m", StartedAt: now}
		payload, err := json.Marshal(row)
		require.NoError(t, err)
		keys := usageInflightKeys(int64(uid))
		_, err = server.SAdd(usageInflightUsersKey, uidText)
		require.NoError(t, err)
		server.HSet(keys[0], "r", string(payload))
		_, err = server.ZAdd(keys[1], float64(now.Add(time.Minute).UnixMilli()), "r")
		require.NoError(t, err)
		server.HSet(keys[2], "r", `{"m":"m"}`)
	}
	for _, filter := range []service.UsageInflightFilter{{}, {Model: "m"}} {
		n, err := store.Count(ctx, 0, filter)
		require.NoError(t, err)
		require.Equal(t, owners, n)
	}
	service.SetUsageInflightStore(store)
	t.Cleanup(func() { service.SetUsageInflightStore(nil) })
	last, total, err := service.QueryUsageInflight(ctx, 0, 51, service.UsageInflightFilter{Model: "m"})
	require.NoError(t, err)
	require.Equal(t, owners, total)
	require.Len(t, last, 5)
	require.EqualValues(t, 501, last[0].UserID)
}
