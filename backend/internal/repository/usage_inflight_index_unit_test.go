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
