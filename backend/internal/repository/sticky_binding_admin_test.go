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

func TestStickyBindingAdminScopedDetach(t *testing.T) {
	ctx := context.Background()
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer client.Close()
	cache := NewGatewayCache(client).(*gatewayCache)
	group := int64(2)
	const openai = "openai:0123456789abcdef"
	protected := []string{"openai:response:abcdef", "openai:http-response-owner:user:abcd", "openai:http-response-owner:key:abcd", "openai:grok-video:123", "openai:other", "other:task"}
	for _, session := range append(protected, openai, "claude-sid", "gemini:digest:abc12345:def54321") {
		require.NoError(t, cache.SetSessionAccountID(ctx, group, session, 12, time.Hour))
	}
	require.NoError(t, cache.SetSessionAccountID(ctx, 3, "claude-sid", 12, time.Hour))
	f := service.StickyBindingFilter{GroupID: &group, AccountID: 12}
	list, err := cache.ScanStickyBindings(ctx, f)
	require.NoError(t, err)
	require.Len(t, list.Items, 3)
	for _, row := range list.Items {
		require.NotContains(t, row.Session, "claude-sid")
		require.EqualValues(t, 3600, row.TTL)
		if row.Kind == "openai" {
			f.Session = row.Session
		}
	}
	require.NotEmpty(t, f.Session)
	require.NoError(t, cache.SetSessionAccountID(ctx, group, openai, 99, time.Hour))
	res, err := cache.DetachStickyBindings(ctx, f)
	require.NoError(t, err)
	require.Zero(t, res.Detached)
	f.AccountID = 99
	res, err = cache.DetachStickyBindings(ctx, f)
	require.NoError(t, err)
	require.Equal(t, 1, res.Detached)
	id, err := cache.GetSessionAccountID(ctx, group, openai)
	require.NoError(t, err)
	require.EqualValues(t, -1, id)
	bound, err := cache.CompareAndBindSessionAccountID(ctx, group, openai, 77, nil, time.Minute)
	require.NoError(t, err)
	require.True(t, bound)
	_, err = cache.DetachStickyBindings(ctx, service.StickyBindingFilter{})
	require.Error(t, err)
	res, err = cache.DetachStickyBindings(ctx, service.StickyBindingFilter{AccountID: 12, GroupID: &group})
	require.NoError(t, err)
	require.Equal(t, 2, res.Detached)
	for _, key := range protected {
		require.True(t, mr.Exists(buildSessionKey(group, key)))
	}
	require.True(t, mr.Exists(buildSessionKey(3, "claude-sid")))
}
