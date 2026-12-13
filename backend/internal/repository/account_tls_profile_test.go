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
