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
	"github.com/stretchr/testify/require"
)

func forkUsageTestConn(t *testing.T) (context.Context, *sql.Conn) {
	t.Helper()
	socket := os.Getenv("SUB2API_FORK_QA_SOCKET")
	if socket == "" {
		t.Skip("requires disposable PostgreSQL socket")
	}
	require.Equal(t, "/dev/shm", filepath.Dir(socket))
	require.True(t, strings.HasPrefix(filepath.Base(socket), "sub2api-fork-qa."))
	target := url.URL{Scheme: "postgres", User: url.User("release_qa"), Path: "/fork_qa", RawQuery: url.Values{"host": {socket}, "sslmode": {"disable"}}.Encode()}
	db, err := sql.Open("postgres", target.String())
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	conn, err := db.Conn(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	var local bool
	require.NoError(t, conn.QueryRowContext(ctx, `SELECT current_database()='fork_qa' AND current_user='release_qa' AND inet_server_addr() IS NULL`).Scan(&local))
	require.True(t, local)
	return ctx, conn
}

func TestCacheDiagnosisPostgres(t *testing.T) {
	ctx, conn := forkUsageTestConn(t)
	_, err := conn.ExecContext(ctx, `CREATE TEMP TABLE usage_logs (
	 id bigint PRIMARY KEY, user_id bigint, api_key_id bigint, account_id bigint, group_id bigint, session_id text,
	 channel_id bigint, model text, upstream_model text, upstream_response_model text, input_tokens int NOT NULL DEFAULT 0,
	 cache_creation_tokens int NOT NULL DEFAULT 0, cache_read_tokens int NOT NULL DEFAULT 0, billing_mode text,
	 image_count int DEFAULT 0, image_input_tokens int DEFAULT 0, image_output_tokens int DEFAULT 0,
	 video_count int DEFAULT 0, media_delivered_units int, media_provider_units int, cache_ttl_overridden boolean DEFAULT false,
	 native_compaction_v2 boolean DEFAULT false, retry_count int DEFAULT 0, created_at timestamptz NOT NULL)`)
	require.NoError(t, err)
	now := time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC)
	insert := func(id, user, key int64, group any, session string, at time.Time, input, read int, mode string, compact bool) {
		t.Helper()
		_, e := conn.ExecContext(ctx, `INSERT INTO usage_logs(id,user_id,api_key_id,account_id,group_id,session_id,model,created_at,input_tokens,cache_read_tokens,billing_mode,native_compaction_v2) VALUES($1,$2,$3,1,$4,$5,'model',$6,$7,$8,$9,$10)`, id, user, key, group, session, at, input, read, mode, compact)
		require.NoError(t, e)
	}
	insert(1, 1, 1, nil, "s", now.Add(-24*time.Hour), 10, 90, "token", false)
	insert(2, 1, 1, nil, "s", now.Add(-24*time.Hour-time.Microsecond), 10, 90, "token", false)
	insert(3, 2, 1, nil, "s", now.Add(-time.Minute), 10, 90, "token", false)
	insert(4, 1, 2, nil, "s", now.Add(-time.Minute), 10, 90, "token", false)
	insert(5, 1, 1, int64(3), "s", now.Add(-time.Minute), 10, 90, "token", false)
	insert(6, 1, 1, nil, "different", now.Add(-time.Minute), 10, 90, "token", false)
	insert(7, 1, 1, nil, "s", now.Add(-time.Minute), 0, 100, "token", false)
	insert(8, 1, 1, nil, "s", now.Add(-time.Second), 10, 90, "image", false)
	insert(9, 1, 1, nil, "s", now.Add(-time.Second), 0, 0, "token", true)
	insert(10, 1, 1, nil, "s", now, 80, 20, "token", false)
	insert(11, 1, 1, nil, "s", now, 20, 80, "token", false)
	repo := &usageLogRepository{sql: conn}
	rows, err := repo.CacheDiagnosisRows(ctx, 10)
	require.NoError(t, err)
	require.NotNil(t, rows.Previous)
	require.True(t, now.Add(-24*time.Hour).Equal(rows.Previous.CreatedAt))
	require.True(t, rows.CompactionBetween)
	result := service.DiagnoseUsageCache(*rows)
	require.Equal(t, "compared", result.Status)
	require.InDelta(t, 70, *result.DropPP, 1e-9)
	rows, err = repo.CacheDiagnosisRows(ctx, 11)
	require.NoError(t, err)
	require.True(t, now.Equal(rows.Previous.CreatedAt))
	require.EqualValues(t, 80, rows.Previous.Input)
	result = service.DiagnoseUsageCache(*rows)
	require.Len(t, result.Trend, 3)
	require.EqualValues(t, 90, result.Trend[0].Read)
	require.EqualValues(t, 20, result.Trend[1].Read)
	require.EqualValues(t, 80, result.Trend[2].Read)
	require.NotContains(t, result.Signals, "compaction")
	for i := int64(12); i <= 17; i++ {
		insert(i, 1, 1, nil, "s", now, 100, int(i), "token", false)
	}
	rows, err = repo.CacheDiagnosisRows(ctx, 17)
	require.NoError(t, err)
	require.Len(t, rows.History, 5)
	require.EqualValues(t, 12, rows.History[4].Read)
	_, err = repo.CacheDiagnosisRows(ctx, 999)
	require.ErrorIs(t, err, sql.ErrNoRows)
}
