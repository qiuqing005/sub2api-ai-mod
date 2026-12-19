//go:build unit

package repository

import (
	"context"
	"database/sql"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestOAuthRefreshCooldownCache(t *testing.T) {
	server := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: server.Addr()})
	defer rdb.Close()
	cache := &tempUnschedCache{rdb: rdb}
	ctx := context.Background()
	until := time.Now().Add(time.Hour)
	reason := "OAuth 401: expired"
	for _, tc := range []struct {
		id           int64
		code         int
		extraSeconds int64
		remove       bool
	}{
		{1, 0, 0, true}, {2, 401, 0, true}, {3, 403, 0, false}, {4, 0, 60, false},
	} {
		state := &service.TempUnschedState{StatusCode: tc.code, ErrorMessage: reason, UntilUnix: until.Unix() + tc.extraSeconds}
		require.NoError(t, cache.SetTempUnsched(ctx, tc.id, state))
		expected := reason
		if tc.code == 401 {
			var err error
			expected, err = server.Get(tempUnschedPrefix + "2")
			require.NoError(t, err)
		}
		require.NoError(t, cache.DeleteOAuthRefreshCooldownIfUnchanged(ctx, tc.id, until, expected))
		current, err := cache.GetTempUnsched(ctx, tc.id)
		require.NoError(t, err)
		if tc.remove {
			require.Nil(t, current)
		} else {
			require.Equal(t, state, current)
		}
	}
}

func TestOAuthRefreshMutationPostgres(t *testing.T) {
	socket := os.Getenv("OAUTH_REFRESH_TEST_SOCKET")
	user, database := "oauth_test", "postgres"
	if qa := os.Getenv("SUB2API_FORK_QA_SOCKET"); qa != "" {
		require.Equal(t, "/dev/shm", filepath.Dir(qa))
		require.True(t, strings.HasPrefix(filepath.Base(qa), "sub2api-fork-qa."))
		socket, user, database = qa, "release_qa", "fork_qa"
	}
	if socket == "" {
		t.Skip("requires isolated PostgreSQL socket")
	}
	require.True(t, filepath.IsAbs(socket))
	target := url.URL{Scheme: "postgres", User: url.User(user), Path: "/" + database,
		RawQuery: url.Values{"host": {socket}, "sslmode": {"disable"}}.Encode()}
	db, err := sql.Open("postgres", target.String())
	require.NoError(t, err)
	defer db.Close()
	db.SetMaxOpenConns(1)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	exec := func(query string, args ...any) {
		t.Helper()
		_, err := db.ExecContext(ctx, query, args...)
		require.NoError(t, err)
	}
	exec(`SET search_path = pg_temp;
		CREATE TEMP TABLE accounts(id bigint PRIMARY KEY, platform text, type text, status text,
			credentials jsonb, proxy_id bigint, parent_account_id bigint, schedulable boolean,
			error_message text, deleted_at timestamptz, updated_at timestamptz,
			temp_unschedulable_until timestamptz, temp_unschedulable_reason text);
		CREATE TEMP TABLE proxies(id bigint PRIMARY KEY, status text, updated_at timestamptz, deleted_at timestamptz);
		CREATE TEMP TABLE scheduler_outbox(event_type text, account_id bigint, group_id bigint, payload jsonb);
		INSERT INTO accounts(id,platform,type,status,credentials,proxy_id,schedulable)
		VALUES (10,'openai','oauth','active','{"_token_version":2,"refresh_token":"second"}',11,true)`)
	now := time.Now().UTC().Truncate(time.Microsecond)
	exec("INSERT INTO proxies(id,status,updated_at) VALUES (11,'active',$1)", now)
	repo := newAccountRepositoryWithSQL(nil, db, nil)
	proxyID := int64(11)
	a := &service.Account{ID: 10, Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth, Status: service.StatusActive,
		Credentials: map[string]any{"_token_version": 1, "refresh_token": "first"},
		ProxyID:     &proxyID, Proxy: &service.Proxy{ID: proxyID, Status: service.StatusActive, UpdatedAt: now}}
	check := func(status string, schedulable bool, reason string, events int) {
		t.Helper()
		var actualStatus, actualReason, token string
		var enabled bool
		var count int
		require.NoError(t, db.QueryRowContext(ctx, `SELECT status,schedulable,COALESCE(temp_unschedulable_reason,''),
			credentials->>'refresh_token', (SELECT count(*) FROM scheduler_outbox WHERE account_id=10 AND event_type=$1)
			FROM accounts WHERE id=10`, service.SchedulerOutboxEventAccountChanged).Scan(&actualStatus, &enabled, &actualReason, &token, &count))
		require.Equal(t, status, actualStatus)
		require.Equal(t, schedulable, enabled)
		require.Equal(t, reason, actualReason)
		require.Equal(t, a.GetCredential("refresh_token"), token)
		require.Equal(t, events, count)
	}
	until := now.Add(time.Hour)
	fail := func(deadline *time.Time, want bool) {
		t.Helper()
		applied, err := repo.SetOAuthRefreshFailureIfUnchanged(ctx, a, deadline, "rejected")
		require.NoError(t, err)
		require.Equal(t, want, applied)
	}
	fail(nil, false)
	fail(&until, false)
	a.Credentials = map[string]any{"_token_version": 2, "refresh_token": "second"}
	exec("UPDATE proxies SET updated_at=updated_at + interval '1 minute'")
	fail(nil, false)
	exec("UPDATE proxies SET updated_at=$1, status='disabled'", now)
	fail(&until, false)
	exec("UPDATE accounts SET proxy_id=NULL")
	fail(nil, false)
	check("active", true, "", 0)
	a.ProxyID, a.Proxy = nil, nil
	exec(`UPDATE accounts SET temp_unschedulable_until=$1, temp_unschedulable_reason='403'`, now.Add(time.Minute))
	fail(&until, false)
	check("active", true, "403", 0)
	exec(`UPDATE accounts SET temp_unschedulable_until=NULL, temp_unschedulable_reason=NULL`)
	fail(&until, true)
	check("active", true, "rejected", 1)
	a.TempUnschedulableUntil, a.TempUnschedulableReason = &until, "OAuth 401: expired"
	clearCooldown := func(want bool) {
		t.Helper()
		applied, err := repo.ClearOAuthRefreshCooldownIfUnchanged(ctx, a)
		require.NoError(t, err)
		require.Equal(t, want, applied)
	}
	clearCooldown(false)
	exec("UPDATE accounts SET temp_unschedulable_reason=$1, temp_unschedulable_until=$2", a.TempUnschedulableReason, until)
	rotated := map[string]any{"_token_version": 3, "access_token": "new", "refresh_token": "third"}
	applied, err := repo.UpdateOpenAIOAuthCredentialsIfUnchanged(ctx, a.ID, a.Credentials, a.ProxyID, rotated)
	require.NoError(t, err)
	require.True(t, applied)
	clearCooldown(false) // Old credentials no longer own the matching cooldown.
	a.Credentials = rotated
	exec("UPDATE accounts SET temp_unschedulable_until=$1", now.Add(2*time.Hour))
	clearCooldown(false)
	check("active", true, a.TempUnschedulableReason, 2)
	exec("UPDATE accounts SET temp_unschedulable_until=$1", until)
	clearCooldown(true)
	check("active", true, "", 3)
	exec(`ALTER TABLE scheduler_outbox ADD CONSTRAINT reject_event CHECK (false) NOT VALID`)
	applied, err = repo.SetOAuthRefreshFailureIfUnchanged(ctx, a, nil, "rejected")
	require.Error(t, err)
	require.False(t, applied)
	check("active", true, "", 3)
	exec(`ALTER TABLE scheduler_outbox DROP CONSTRAINT reject_event`)
	fail(nil, true)
	fail(nil, false)
	check("error", false, "", 4)
}
