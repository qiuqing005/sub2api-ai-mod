//go:build unit

package repository

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestBrowserIdentityPostgresReauthorizationFencesOldClaims(t *testing.T) {
	client, db, store, svc, rdb := browserPostgresFixture(t)
	ctx := context.Background()
	a := &service.Account{Name: "reauth", Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth, Status: service.StatusActive, Schedulable: true, Credentials: map[string]any{"access_token": "initial", "chatgpt_account_id": "subject-a"}, Extra: map[string]any{"base_rpm": 90}}
	id, err := svc.Prepare(ctx, "admin:1", service.BrowserPreauthInput{Platform: a.Platform, Mode: "auto", Language: "en-US"})
	require.NoError(t, err)
	require.NoError(t, svc.RecordAuthorization(ctx, id, "admin:1", a.Platform, nil, a.Credentials))
	a, err = svc.ClaimAccount(ctx, id, "admin:1", a, nil)
	require.NoError(t, err)
	prepare := func() string {
		p, err := svc.Prepare(ctx, "admin:1", service.BrowserPreauthInput{Platform: a.Platform, Mode: "auto", Language: "en-US", TargetAccountID: a.ID})
		require.NoError(t, err)
		require.NoError(t, svc.RecordAuthorization(ctx, p, "admin:1", a.Platform, nil, map[string]any{"access_token": "reauthorized"}))
		return p
	}
	p, stale := prepare(), prepare()
	a.Credentials = map[string]any{"access_token": "reauthorized", "chatgpt_account_id": "subject-b"}
	// A concurrent proxy edit must not bind cookies obtained on the old proxy.
	_, err = client.Account.UpdateOneID(a.ID).SetProxyID(73).Save(ctx)
	require.NoError(t, err)
	_, err = svc.ClaimReauthorization(ctx, p, "admin:1", a, nil)
	require.ErrorIs(t, err, service.ErrBrowserPreauthMismatch)
	_, err = client.Account.UpdateOneID(a.ID).ClearProxyID().Save(ctx)
	require.NoError(t, err)
	a, err = store.accounts.GetByID(ctx, a.ID)
	require.NoError(t, err)
	a.Credentials = map[string]any{"access_token": "reauthorized", "chatgpt_account_id": "subject-b"}
	a, err = svc.ClaimReauthorization(ctx, p, "admin:1", a, nil)
	require.NoError(t, err)
	require.Equal(t, int64(2), service.BrowserIdentityForAccount(a).Generation)
	require.EqualValues(t, 90, a.Extra["base_rpm"])
	require.Equal(t, "ready", a.GetExtraString("browser_id_handover_status"))
	_, err = svc.ClaimReauthorization(ctx, stale, "admin:1", a, nil)
	require.ErrorIs(t, err, service.ErrBrowserPreauthMismatch, "stale authorization must not ask the operator to retry forever")
	require.NoError(t, rdb.FlushAll(ctx).Err())
	replayed, err := svc.ClaimReauthorization(ctx, p, "admin:1", a, nil)
	require.NoError(t, err)
	require.Equal(t, a.ID, replayed.ID)
	require.Error(t, store.MarkReady(ctx, a.ID, id, 1))
	old, err := store.FindPreauthAccount(ctx, id)
	require.NoError(t, err)
	require.Equal(t, a.ID, old.ID, "old authorization stays permanently consumed")
	var count int
	require.NoError(t, db.QueryRow("SELECT COUNT(*) FROM browser_identity_claims").Scan(&count))
	require.Equal(t, 2, count)
	_, err = store.accounts.BulkUpdate(ctx, []int64{a.ID}, service.AccountBulkUpdate{Extra: map[string]any{"browser_id_lang": "ja-JP"}})
	require.NoError(t, err)
	a, err = store.accounts.GetByID(ctx, a.ID)
	require.NoError(t, err)
	require.Equal(t, "ja-JP", a.GetExtraString("browser_id_lang"))
	_, err = client.Account.UpdateOneID(a.ID).SetDeletedAt(time.Now()).Save(ctx)
	require.NoError(t, err)
	_, err = store.FindPreauthAccount(ctx, id)
	require.Error(t, err, "a consumed authorization cannot recreate a deleted account")
}

func TestBrowserBootstrapMissingDestinationAndCapacity(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer rdb.Close()
	s := &browserIdentityStore{redis: rdb}
	ctx := context.Background()
	snapshot, err := s.Load(ctx, "preauth:bounded")
	require.NoError(t, err)
	require.NoError(t, s.Bootstrap(ctx, "bounded", "account:bounded", snapshot))
	require.NoError(t, rdb.Del(ctx, browserStoreKey("cookies", "account:bounded")).Err())
	require.Error(t, s.Bootstrap(ctx, "bounded", "account:bounded", snapshot), "a marker without cookies cannot complete handover")
	for n := 0; n < 60; n++ {
		ok, err := s.SaveRecord(ctx, fmt.Sprintf("slot:%d", n), "", `{"Operator":"admin:limited","State":"unclaimed"}`, time.Minute)
		require.NoError(t, err)
		require.True(t, ok)
	}
	_, err = s.SaveRecord(ctx, "slot:overflow", "", `{"Operator":"admin:limited","State":"unclaimed"}`, time.Minute)
	require.Error(t, err)
}
