//go:build unit

package repository

import (
	"context"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestSessionLimitRollbackOwnership(t *testing.T) {
	ctx := context.Background()
	server := miniredis.RunT(t)
	server.SetTime(time.Now())
	rdb := redis.NewClient(&redis.Options{Addr: server.Addr()})
	defer rdb.Close()
	cache := NewSessionLimitCache(rdb, 5)
	owned := cache.(service.SessionLimitOwnershipCache)
	for i, scenario := range []string{"exclusive", "reused", "refreshed", "legacy", "recreated"} {
		t.Run(scenario, func(t *testing.T) {
			id := int64(i + 1)
			register := func(owner string, wantCreated bool) {
				t.Helper()
				allowed, created, err := owned.RegisterSessionWithOwner(ctx, id, "s", 1, time.Minute, owner)
				require.NoError(t, err)
				require.True(t, allowed)
				require.Equal(t, wantCreated, created)
			}
			release := func(owner string) {
				t.Helper()
				require.NoError(t, owned.UnregisterSessionIfOwner(ctx, id, "s", owner))
			}
			register("first", true)
			release("")
			release("wrong")
			allowed, created, err := owned.RegisterSessionWithOwner(ctx, id, "other", 1, time.Minute, "other")
			require.NoError(t, err)
			require.False(t, allowed || created)
			switch scenario {
			case "reused":
				register("second", false)
				release("second")
			case "refreshed":
				require.NoError(t, cache.RefreshSession(ctx, id, "s", time.Minute))
			case "legacy":
				allowed, err := cache.RegisterSession(ctx, id, "s", 1, time.Minute)
				require.NoError(t, err)
				require.True(t, allowed)
			case "recreated":
				release("first")
				register("second", true)
			}
			release("first")
			release("first")
			active, err := cache.IsSessionActive(ctx, id, "s")
			require.NoError(t, err)
			require.Equal(t, scenario != "exclusive", active)
			if scenario == "recreated" {
				release("second")
				count, err := cache.GetActiveSessionCount(ctx, id)
				require.NoError(t, err)
				require.Zero(t, count)
			}
		})
	}
}
