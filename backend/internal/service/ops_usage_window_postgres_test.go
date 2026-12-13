//go:build unit

package service

import (
	"context"
	"database/sql"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestOpsUsageWindowPostgres(t *testing.T) {
	socket := os.Getenv("SUB2API_FORK_QA_SOCKET")
	if socket == "" {
		t.Skip("requires disposable PostgreSQL socket")
	}
	require.Equal(t, "/dev/shm", filepath.Dir(socket))
	require.True(t, strings.HasPrefix(filepath.Base(socket), "sub2api-fork-qa."))
	addr := url.URL{Scheme: "postgres", User: url.User("release_qa"), Path: "/fork_qa",
		RawQuery: url.Values{"host": {socket}, "sslmode": {"disable"}}.Encode()}
	db, err := sql.Open("postgres", addr.String())
	require.NoError(t, err)
	defer db.Close()
	db.SetMaxOpenConns(1)
	ctx := t.Context()
	exec := func(q string, args ...any) {
		t.Helper()
		_, err := db.ExecContext(ctx, q, args...)
		require.NoError(t, err)
	}
	exec(`CREATE TEMP TABLE usage_logs(created_at timestamptz, input_tokens int, output_tokens int,
		cache_creation_tokens int, cache_read_tokens int, duration_ms int, first_token_ms int)`)
	start := time.Now().UTC().Truncate(time.Minute)
	c := &OpsMetricsCollector{db: db}
	checkEmpty := func(ctx context.Context) {
		n, tokens, dur, first, err := c.queryUsageWindow(ctx, start, start.Add(time.Minute))
		require.NoError(t, err)
		require.Zero(t, n)
		require.Zero(t, tokens)
		require.Zero(t, dur)
		require.Zero(t, first)
	}
	checkEmpty(ctx)
	exec(`INSERT INTO usage_logs VALUES
		($1,1,2,3,4,10,NULL), ($1,1,2,3,4,20,5), ($1,1,2,3,4,NULL,7),
		($1,1,2,3,4,NULL,NULL), ($2,90,90,90,90,999,999)`, start, start.Add(time.Minute))
	n, tokens, dur, first, err := c.queryUsageWindow(ctx, start, start.Add(time.Minute))
	require.NoError(t, err)
	require.EqualValues(t, 4, n)
	require.EqualValues(t, 40, tokens)
	require.Equal(t, []int{15, 19, 20, 20, 20}, []int{*dur.p50, *dur.p90, *dur.p95, *dur.p99, *dur.max})
	require.Equal(t, 15.0, *dur.avg)
	require.Equal(t, []int{6, 7, 7, 7, 7}, []int{*first.p50, *first.p90, *first.p95, *first.p99, *first.max})
	require.Equal(t, 6.0, *first.avg)
	exec(`INSERT INTO usage_logs VALUES ($1,1500000000,750000000,0,17,NULL,NULL)`, start)
	n, tokens, _, _, err = c.queryUsageWindow(ctx, start, start.Add(time.Minute))
	require.NoError(t, err)
	require.EqualValues(t, 5, n)
	require.EqualValues(t, 2250000057, tokens)
}
