//go:build unit

package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"entgo.io/ent/dialect/sql/schema"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/ent/migrate"
	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/chatgptcookies"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

type browserRepoSettings struct{ service.SettingRepository }

func (browserRepoSettings) GetValue(context.Context, string) (string, error) { return "true", nil }

func browserPostgresFixture(t *testing.T) (*dbent.Client, *sql.DB, *browserIdentityStore, *service.BrowserIdentityService, *redis.Client) {
	t.Helper()
	dsn := os.Getenv("BROWSER_ID_TEST_DSN")
	if socket := os.Getenv("SUB2API_FORK_QA_SOCKET"); socket != "" {
		require.Equal(t, "/dev/shm", filepath.Dir(socket))
		require.True(t, strings.HasPrefix(filepath.Base(socket), "sub2api-fork-qa."))
		dsn = "host=" + socket + " user=release_qa dbname=fork_qa sslmode=disable"
	} else if dsn == "" {
		t.Skip("isolated BROWSER_ID_TEST_DSN required")
	} else {
		require.Contains(t, dsn, "host=127.0.0.1", "local disposable PostgreSQL only")
	}
	base, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	name := fmt.Sprintf("browser_identity_%d", time.Now().UnixNano())
	_, err = base.Exec("CREATE SCHEMA " + name)
	require.NoError(t, err)
	db, err := sql.Open("postgres", dsn+" search_path="+name)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close(); _, _ = base.Exec("DROP SCHEMA " + name + " CASCADE"); _ = base.Close() })
	driver := entsql.OpenDB(dialect.Postgres, db)
	client := dbent.NewClient(dbent.Driver(driver))
	require.NoError(t, migrate.Create(context.Background(), migrate.NewSchema(driver), []*schema.Table{migrate.ProxiesTable, migrate.AccountsTable, migrate.GroupsTable, migrate.AccountGroupsTable, migrate.TLSFingerprintProfilesTable}, migrate.WithForeignKeys(false)))
	_, err = db.Exec(`CREATE TABLE scheduler_outbox(id BIGSERIAL PRIMARY KEY,event_type TEXT,account_id BIGINT,group_id BIGINT,payload JSONB,dedup_key TEXT,created_at TIMESTAMPTZ DEFAULT NOW()); CREATE UNIQUE INDEX browser_outbox_dedup ON scheduler_outbox(dedup_key) WHERE dedup_key IS NOT NULL`)
	require.NoError(t, err)
	migration, err := os.ReadFile("../../migrations/248q1_browser_identity.sql")
	require.NoError(t, err)
	_, err = db.Exec(string(migration))
	require.NoError(t, err)
	repo := NewAdminAccountRepository(client, db, nil)
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	store := NewBrowserIdentityStore(client, rdb, repo).(*browserIdentityStore)
	cfg := &config.Config{}
	cfg.JWT.Secret = "local-browser-validation-key-0123456789"
	svc, err := service.NewBrowserIdentityService(store, browserRepoSettings{}, repo, nil, cfg)
	require.NoError(t, err)
	return client, db, store, svc, rdb
}

func TestBrowserIdentityPostgresHandoverRollbackAndRedisRecovery(t *testing.T) {
	client, db, store, svc, rdb := browserPostgresFixture(t)
	ctx := context.Background()
	group, err := client.Group.Create().SetName("browser-group").Save(ctx)
	require.NoError(t, err)
	newAccount := func() *service.Account {
		return &service.Account{Name: "local-browser-test", Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth, Status: service.StatusActive, Schedulable: true, Concurrency: 5, Credentials: map[string]any{"access_token": "local-only", "chatgpt_account_id": "subject-1"}, Extra: map[string]any{}}
	}
	id, err := svc.Prepare(ctx, "admin:1", service.BrowserPreauthInput{Platform: service.PlatformOpenAI, Mode: "auto", Language: "en-US"})
	require.NoError(t, err)
	require.NoError(t, svc.RecordAuthorization(ctx, id, "admin:1", service.PlatformOpenAI, nil, newAccount().Credentials))
	_, err = db.Exec(`ALTER TABLE account_groups ADD CONSTRAINT browser_injected_failure CHECK (false) NOT VALID`)
	require.NoError(t, err)
	_, err = svc.ClaimAccount(ctx, id, "admin:1", newAccount(), []int64{group.ID})
	require.Error(t, err)
	var count int
	require.NoError(t, db.QueryRow("SELECT COUNT(*) FROM accounts").Scan(&count))
	require.Zero(t, count)
	_, err = db.Exec(`ALTER TABLE account_groups DROP CONSTRAINT browser_injected_failure`)
	require.NoError(t, err)
	a, err := svc.ClaimAccount(ctx, id, "admin:1", newAccount(), []int64{group.ID})
	require.NoError(t, err)
	require.Equal(t, "ready", a.GetExtraString("browser_id_handover_status"))
	require.True(t, a.Schedulable)
	require.Equal(t, []int64{group.ID}, a.GroupIDs)
	require.NoError(t, rdb.FlushAll(ctx).Err())
	replayed, err := svc.ClaimAccount(ctx, id, "admin:1", newAccount(), []int64{group.ID})
	require.NoError(t, err)
	require.Equal(t, a.ID, replayed.ID)
	require.NoError(t, db.QueryRow("SELECT COUNT(*) FROM accounts").Scan(&count))
	require.Equal(t, 1, count)
	_, err = db.Exec(`UPDATE accounts SET extra=jsonb_set(extra,'{browser_id_handover_status}','"pending"')||'{"browser_id_resume_schedulable":true}'::jsonb,schedulable=false WHERE id=$1`, a.ID)
	require.NoError(t, err)
	require.NoError(t, store.accounts.SetSchedulable(ctx, a.ID, true))
	stillPending, err := store.accounts.GetByID(ctx, a.ID)
	require.NoError(t, err)
	require.False(t, stillPending.Schedulable, "enable scheduling cannot bypass unfinished cookie handover")
	require.NoError(t, store.accounts.SetSchedulable(ctx, a.ID, false))
	require.NoError(t, store.MarkReady(ctx, a.ID, id, 1))
	a, err = store.accounts.GetByID(ctx, a.ID)
	require.NoError(t, err)
	require.False(t, a.Schedulable, "handover must preserve an explicit administrative stop")
	require.NoError(t, store.accounts.SetSchedulable(ctx, a.ID, true))
	a, err = store.accounts.GetByID(ctx, a.ID)
	require.NoError(t, err)
	require.True(t, a.Schedulable, "ready accounts keep normal scheduling controls")
	oldSeed := a.GetExtraString("browser_id_seed")
	_, err = svc.Reset(ctx, a.ID)
	require.NoError(t, err)
	a, err = store.accounts.GetByID(ctx, a.ID)
	require.NoError(t, err)
	require.NotEqual(t, oldSeed, a.GetExtraString("browser_id_seed"))
	require.NoError(t, store.accounts.UpdateExtra(ctx, a.ID, map[string]any{"browser_id_seed": "injected", "browser_id_gen": 0}))
	after, err := store.accounts.GetByID(ctx, a.ID)
	require.NoError(t, err)
	require.Equal(t, a.GetExtraString("browser_id_seed"), after.GetExtraString("browser_id_seed"))
	_, err = store.accounts.BulkUpdate(ctx, []int64{a.ID}, service.AccountBulkUpdate{Credentials: map[string]any{"chatgpt_account_id": "subject-2"}})
	require.NoError(t, err)
	after, err = store.accounts.GetByID(ctx, a.ID)
	require.NoError(t, err)
	require.NotEqual(t, a.GetExtraString("browser_id_subject_hash"), after.GetExtraString("browser_id_subject_hash"))
}

func TestBrowserRedisCASAndOneTimeBootstrap(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer rdb.Close()
	s := &browserIdentityStore{redis: rdb}
	ctx := context.Background()
	original, err := s.Load(ctx, "preauth:one")
	require.NoError(t, err)
	updated := original
	updated.CapturedAt = time.Now()
	committed, ok, err := s.CAS(ctx, original, updated)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, original.Revision+1, committed.Revision)
	_, ok, err = s.CAS(ctx, original, updated)
	require.NoError(t, err)
	require.False(t, ok)
	require.NoError(t, s.Bootstrap(ctx, "one", "account:1", committed))
	dest, err := s.Load(ctx, "account:1")
	require.NoError(t, err)
	dest.CapturedAt = time.Now().Add(time.Second)
	advanced, ok, err := s.CAS(ctx, dest, dest)
	require.NoError(t, err)
	require.True(t, ok)
	require.NoError(t, s.Bootstrap(ctx, "one", "account:1", committed))
	dest, err = s.Load(ctx, "account:1")
	require.NoError(t, err)
	require.Equal(t, advanced.Revision, dest.Revision)
	mr.FastForward(time.Hour)
	fresh, err := s.Load(ctx, "preauth:one")
	require.NoError(t, err)
	require.NotEqual(t, original.Epoch, fresh.Epoch)
	_, ok, err = s.CAS(ctx, committed, committed)
	require.NoError(t, err)
	require.False(t, ok)
	raw, _ := json.Marshal(chatgptcookies.Snapshot{ScopeKey: "wrong", Epoch: "old", Revision: 1, ValidUntil: time.Now().Add(time.Hour)})
	require.NoError(t, rdb.Set(ctx, browserStoreKey("cookies", "broken"), raw, time.Hour).Err())
	_, err = s.Load(ctx, "broken")
	require.ErrorIs(t, err, chatgptcookies.ErrSnapshotConflict)
	for _, key := range mr.Keys() {
		require.False(t, strings.Contains(key, "token"))
	}
}
