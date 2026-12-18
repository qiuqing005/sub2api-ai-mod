//go:build unit

package repository

import (
	"context"
	"sync"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestBrowserIdentityPostgresSnapshotRestore(t *testing.T) {
	client, db, store, _, _ := browserPostgresFixture(t)
	ctx := context.Background()
	_, err := db.Exec(`CREATE TABLE settings(id bigserial primary key, key text unique, value text NOT NULL, updated_at timestamptz default now())`)
	require.NoError(t, err)
	repo := NewAdminAccountRepository(client, db, nil)
	settings := &settingRepository{client: client}
	s, err := service.NewBrowserIdentityService(store, settings, repo, nil, nil)
	require.NoError(t, err)
	a := &service.Account{Name: "browser-version", Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth, Status: service.StatusActive,
		Credentials: map[string]any{"chatgpt_account_id": "local-test", "access_token": "not-for-health"},
		Extra:       map[string]any{"browser_id_mode": "auto", "enable_tls_fingerprint": true}}
	require.NoError(t, repo.Create(ctx, a))
	snap, err := settings.BrowserOperationAccount(ctx, a.ID)
	require.NoError(t, err)
	require.Equal(t, service.BrowserIdentityForAccount(a), service.BrowserIdentityForAccount(snap))
	require.Equal(t, a.GetTLSFingerprintProfileID(), snap.GetTLSFingerprintProfileID())
	require.NotContains(t, snap.Credentials, "access_token")
	a.Extra["browser_id_lang"] = "zh-CN"
	require.NoError(t, repo.Update(service.WithBrowserIdentityEdit(ctx), a))
	h, err := s.IdentityHealth(ctx, a.ID)
	require.NoError(t, err)
	require.Equal(t, int64(2), h.Browser.Generation)
	require.Len(t, h.History, 1)
	require.True(t, h.History[0].Restorable)
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); _, e := s.RestoreVersion(ctx, a.ID, 1, 2); results <- e }()
	}
	wg.Wait()
	close(results)
	success := 0
	for e := range results {
		if e == nil {
			success++
		} else {
			require.ErrorContains(t, e, "Account changed")
		}
	}
	require.Equal(t, 1, success)
	snap, err = settings.BrowserOperationAccount(ctx, a.ID)
	require.NoError(t, err)
	require.Equal(t, int64(3), service.BrowserIdentityForAccount(snap).Generation)
	require.Equal(t, "en-US", snap.GetExtraString("browser_id_lang"))
	require.NotContains(t, snap.Extra, "browser_id_history")
	_, _, err = s.AcquireAccount(ctx, a)
	require.Error(t, err, "stale identity must not be reused")
	_, err = db.Exec(`INSERT INTO settings(key,value) VALUES('browser_identity_enabled','false')`)
	require.NoError(t, err)
	snap, err = settings.BrowserOperationAccount(ctx, a.ID)
	require.NoError(t, err)
	require.Nil(t, snap)
	_, err = s.RestoreVersion(ctx, a.ID, 2, 3)
	require.Error(t, err)
}
