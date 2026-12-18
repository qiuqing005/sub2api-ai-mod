//go:build unit

package repository

import (
	"context"
	"os"
	"sync"
	"testing"

	"github.com/Wei-Shaw/sub2api/ent/tlsfingerprintprofile"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestBrowserIdentityPostgresCrossChannelBatch(t *testing.T) {
	client, db, _, _, _ := browserPostgresFixture(t)
	repo := NewAdminAccountRepository(client, db, nil)
	ctx := t.Context()
	rows := []*service.Account{
		{Platform: "gemini", Type: "oauth"},
		{Platform: "anthropic", Type: "setup-token"},
		{Platform: "grok", Type: "oauth", Extra: map[string]any{"browser_id_mode": "custom", "browser_id_template": "ff120-macos", "browser_id_lang": "ja-JP"}},
		{Platform: "openai", Type: "apikey"},
	}
	ids := []int64{}
	for i, a := range rows {
		a.Name, a.Status = a.Platform, service.StatusActive
		require.NoError(t, repo.Create(ctx, a))
		ids = append(ids, a.ID)
		require.Positive(t, ids[i])
	}
	on, off := true, false
	edit := func(browser, tls *bool) {
		_, err := repo.BulkUpdate(ctx, ids, service.AccountBulkUpdate{
			Environment: &service.AccountEnvironmentPatch{Browser: browser, TLS: tls},
		})
		require.NoError(t, err)
	}
	read := func(i int) *service.Account {
		a, err := repo.GetByID(ctx, ids[i])
		require.NoError(t, err)
		return a
	}
	edit(&on, &on)
	a, b, c, key := read(0), read(1), read(2), read(3)
	require.Equal(t, "auto", a.GetExtraString("browser_id_mode"))
	require.NotEmpty(t, b.GetExtraString("browser_id_seed"))
	require.NotEqual(t, a.GetExtraString("browser_id_seed"), b.GetExtraString("browser_id_seed"))
	require.Positive(t, a.GetTLSFingerprintProfileID())
	require.NotEqual(t, a.GetTLSFingerprintProfileID(), b.GetTLSFingerprintProfileID())
	require.Equal(t, "custom", c.GetExtraString("browser_id_mode"))
	require.Equal(t, "ja-JP", c.GetExtraString("browser_id_lang"))
	require.Equal(t, rows[2].GetExtraString("browser_id_seed"), c.GetExtraString("browser_id_seed"))
	require.NotContains(t, key.Extra, "enable_tls_fingerprint")
	require.NotContains(t, key.Extra, "browser_id_mode")
	edit(&on, nil)
	require.Equal(t, a.GetExtraString("browser_id_seed"), read(0).GetExtraString("browser_id_seed"))
	edit(nil, &off)
	require.False(t, read(0).IsTLSFingerprintEnabled())
	require.Equal(t, "custom", read(2).GetExtraString("browser_id_mode"))
	edit(&off, &on)
	require.Equal(t, "off", read(1).GetExtraString("browser_id_mode"))
	require.Equal(t, a.GetTLSFingerprintProfileID(), read(0).GetTLSFingerprintProfileID())
	_, err := db.Exec(`UPDATE accounts SET extra=jsonb_set(extra,'{browser_id_handover_status}','"pending"'),schedulable=false WHERE id=$1`, a.ID)
	require.NoError(t, err)
	patch := &service.AccountEnvironmentPatch{Browser: &on}
	priority := 11
	_, err = repo.BulkUpdate(ctx, ids[:2], service.AccountBulkUpdate{Environment: patch,
		EnvironmentTargets: map[int64]bool{a.ID: true, b.ID: true}, Priority: &priority})
	require.Error(t, err)
	require.NotEqual(t, priority, read(1).Priority)
	_, err = repo.BulkUpdate(ctx, ids[:2], service.AccountBulkUpdate{Environment: patch, Credentials: map[string]any{"sub": "other"}})
	require.Error(t, err)
	require.Empty(t, read(1).GetCredential("sub"))
	_, err = repo.BulkUpdate(ctx, ids[:2], service.AccountBulkUpdate{Environment: patch, Priority: &priority,
		EnvironmentTargets: map[int64]bool{a.ID: false, b.ID: true}, Schedulable: &on})
	require.NoError(t, err)
	require.Equal(t, priority, read(0).Priority)
	require.False(t, read(0).Schedulable)
	require.Equal(t, true, read(0).Extra["browser_id_resume_schedulable"])
	require.Equal(t, "off", read(0).GetExtraString("browser_id_mode"))
	require.Equal(t, "auto", read(1).GetExtraString("browser_id_mode"))
}

func TestAccountTLSPostgresOwnershipAndLifecycle(t *testing.T) {
	client, db, _, _, _ := browserPostgresFixture(t)
	_, err := db.Exec("ALTER TABLE tls_fingerprint_profiles DROP COLUMN owner_account_id")
	require.NoError(t, err)
	migration, err := os.ReadFile("../../migrations/253_account_owned_tls_profiles.sql")
	require.NoError(t, err)
	for i := 0; i < 2; i++ {
		_, err = db.Exec(string(migration))
		require.NoError(t, err)
	}
	ctx := context.Background()
	repo := NewAdminAccountRepository(client, db, nil)
	profiles := NewTLSFingerprintProfileRepository(client)
	newAccount := func(name string) *service.Account {
		return &service.Account{Name: name, Platform: service.PlatformAntigravity, Type: service.AccountTypeOAuth, Status: service.StatusActive,
			Extra: map[string]any{"enable_tls_fingerprint": true}, Credentials: map[string]any{"email": name + "@example.invalid"}}
	}
	a, b := newAccount("first"), newAccount("second")
	require.NoError(t, repo.Create(ctx, a))
	b.Extra["tls_fingerprint_profile_id"] = a.GetTLSFingerprintProfileID()
	require.NoError(t, repo.Create(ctx, b))
	aID, bID := a.GetTLSFingerprintProfileID(), b.GetTLSFingerprintProfileID()
	require.Positive(t, aID)
	require.NotEqual(t, aID, bID, "copying an account cannot copy template ownership")
	pa, err := profiles.GetByID(ctx, aID)
	require.NoError(t, err)
	pb, err := profiles.GetByID(ctx, bID)
	require.NoError(t, err)
	fa, err := tlsfingerprint.Fingerprint(pa.ToTLSProfile())
	require.NoError(t, err)
	fb, err := tlsfingerprint.Fingerprint(pb.ToTLSProfile())
	require.NoError(t, err)
	require.NotEqual(t, fa.JA3, fb.JA3)
	require.NotEqual(t, fa.JA4, fb.JA4)
	require.Error(t, profiles.Delete(ctx, aID))
	_, err = profiles.Update(ctx, pa)
	require.Error(t, err)

	require.NoError(t, repo.UpdateExtra(ctx, a.ID, map[string]any{"enable_tls_fingerprint": false}))
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- repo.UpdateExtra(ctx, a.ID, map[string]any{"enable_tls_fingerprint": true, "tls_fingerprint_profile_id": bID})
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}
	after, err := repo.GetByID(ctx, a.ID)
	require.NoError(t, err)
	require.Equal(t, aID, after.GetTLSFingerprintProfileID())
	count, err := client.TLSFingerprintProfile.Query().Where(tlsfingerprintprofile.OwnerAccountIDEQ(a.ID)).Count(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, count)

	_, err = repo.BulkUpdate(ctx, []int64{a.ID, b.ID}, service.AccountBulkUpdate{Extra: map[string]any{"enable_tls_fingerprint": true, "tls_fingerprint_profile_id": aID}})
	require.NoError(t, err)
	for _, row := range []*service.Account{a, b} {
		after, err := repo.GetByID(ctx, row.ID)
		require.NoError(t, err)
		require.Equal(t, row.GetTLSFingerprintProfileID(), after.GetTLSFingerprintProfileID())
	}

	// Inject failure after template creation; neither account nor template may remain.
	_, err = db.Exec(`ALTER TABLE account_groups ADD CONSTRAINT tls_injected_failure CHECK (false) NOT VALID`)
	require.NoError(t, err)
	g, err := client.Group.Create().SetName("tls-group").Save(ctx)
	require.NoError(t, err)
	c := newAccount("rollback")
	require.Error(t, repo.CreateWithAccountGroups(ctx, c, []service.AccountGroup{{GroupID: g.ID}}))
	count, err = client.TLSFingerprintProfile.Query().Count(ctx)
	require.NoError(t, err)
	require.Equal(t, 2, count)

	// Legacy enabled accounts are repaired idempotently on service startup.
	legacy, err := client.Account.Create().SetName("legacy").SetPlatform("antigravity").SetType("oauth").SetExtra(map[string]any{"enable_tls_fingerprint": true}).Save(ctx)
	require.NoError(t, err)
	backfill := profiles.(*tlsFingerprintProfileRepository)
	require.NoError(t, backfill.EnsureAccountProfiles(ctx))
	first, err := repo.GetByID(ctx, legacy.ID)
	require.NoError(t, err)
	require.Positive(t, first.GetTLSFingerprintProfileID())
	require.NoError(t, backfill.EnsureAccountProfiles(ctx))
	second, err := repo.GetByID(ctx, legacy.ID)
	require.NoError(t, err)
	require.Equal(t, first.GetTLSFingerprintProfileID(), second.GetTLSFingerprintProfileID())
}
