//go:build unit

package repository

import (
	"context"
	"database/sql"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/service"
	_ "github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

func TestUsageRetryInsertAndReadFields(t *testing.T) {
	log := &service.UsageLog{UserID: 1, APIKeyID: 2, AccountID: 3,
		RequestID: "retry-fields", Model: "gemini-test", RetryCount: 3,
		RetryDurationMs: 2345, CacheCreationTokens: 119, CacheCreation30mTokens: 17,
		CacheCreation12hTokens: 102, CreatedAt: time.Now().UTC()}
	prepared := prepareUsageLogInsert(log)
	columns := strings.Split(usageLogSelectColumns, ", ")
	for name, want := range map[string]int{"retry_count": 3, "retry_duration_ms": 2345} {
		index := -1
		for i, column := range columns {
			if column == name {
				index = i
			}
		}
		require.Positive(t, index, "usage queries omit %s", name)
		require.Equal(t, want, prepared.args[index-1], "insert argument for %s", name)
	}
	queries := make(map[string]string)
	queries["batch"], _ = buildUsageLogBatchInsertQuery([]string{"key"}, map[string]usageLogInsertPrepared{"key": prepared})
	queries["best_effort"], _ = buildUsageLogBestEffortInsertQuery([]usageLogInsertPrepared{prepared})
	for name, query := range queries {
		t.Run(name, func(t *testing.T) {
			require.Equal(t, 3, strings.Count(query, "retry_count"))
			require.Equal(t, 3, strings.Count(query, "retry_duration_ms"))
		})
	}
	var captured []string
	db, mock := newSQLCapturingMock(t, &captured)
	repo := &usageLogRepository{sql: db}
	values := append(anySliceToDriverValues([]any{int64(42)}), anySliceToDriverValues(prepared.args)...)
	mock.ExpectQuery("SELECT").WithArgs(int64(42)).WillReturnRows(sqlmock.NewRows(columns).AddRow(values...))
	got, err := repo.GetByID(context.Background(), 42)
	require.NoError(t, err)
	require.Equal(t, 3, got.RetryCount)
	require.Equal(t, 2345, got.RetryDurationMs)
	require.Equal(t, 17, got.CacheCreation30mTokens)
	require.Equal(t, 102, got.CacheCreation12hTokens)
	require.NoError(t, mock.ExpectationsWereMet())
}

// Runs only against the disposable release database, never the application DB.
func TestUsageRetryPostgresRoundTrip(t *testing.T) {
	dsn := os.Getenv("SUB2API_RETRY_TEST_DSN")
	if dsn == "" {
		t.Skip("disposable retry_qa PostgreSQL is required")
	}
	parsed, err := url.Parse(dsn)
	require.NoError(t, err)
	require.Equal(t, "/retry_qa", parsed.Path)
	require.Equal(t, "release_qa", parsed.User.Username())
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	var database string
	require.NoError(t, db.QueryRowContext(ctx, "SELECT current_database()").Scan(&database))
	require.Equal(t, "retry_qa", database)
	require.NoError(t, ApplyMigrations(ctx, db))
	// A second application verifies checksums and the no-op path after migration.
	require.NoError(t, ApplyMigrations(ctx, db))
	_, err = db.ExecContext(ctx, "CREATE TEMP TABLE usage_logs (LIKE public.usage_logs INCLUDING ALL)")
	require.NoError(t, err)
	repo := newUsageLogRepositoryWithSQL(nil, db)
	for _, mode := range []string{"single", "batch", "best_effort", "fallback", "zero"} {
		t.Run(mode, func(t *testing.T) {
			log := &service.UsageLog{UserID: 1, APIKeyID: 2, AccountID: 3,
				RequestID: "retry-" + mode, Model: "gemini-test", RetryCount: 3,
				RetryDurationMs: 2345, InputTokens: 7, OutputTokens: 11,
				CacheCreationTokens: 119, CacheCreation30mTokens: 17, CacheCreation12hTokens: 102,
				ActualCost: 0.125, CreatedAt: time.Now().UTC()}
			if mode == "zero" {
				log.RetryCount, log.RetryDurationMs = 0, 0
			}
			switch mode {
			case "single", "zero":
				_, err = repo.createSingle(ctx, db, log)
			case "batch":
				_, err = repo.Create(ctx, log)
			case "best_effort":
				err = repo.CreateBestEffort(ctx, log)
			case "fallback":
				err = execUsageLogInsertNoResult(ctx, db, prepareUsageLogInsert(log))
			}
			require.NoError(t, err)
			require.NoError(t, db.QueryRowContext(ctx, "SELECT id FROM usage_logs WHERE request_id=$1", log.RequestID).Scan(&log.ID))
			got, err := repo.GetByID(ctx, log.ID)
			require.NoError(t, err)
			require.Equal(t, log.RetryCount, got.RetryCount)
			require.Equal(t, log.RetryDurationMs, got.RetryDurationMs)
			require.Equal(t, log.InputTokens, got.InputTokens)
			require.Equal(t, log.OutputTokens, got.OutputTokens)
			require.Equal(t, log.CacheCreationTokens, got.CacheCreationTokens)
			require.Equal(t, log.CacheCreation30mTokens, got.CacheCreation30mTokens)
			require.Equal(t, log.CacheCreation12hTokens, got.CacheCreation12hTokens)
			require.Equal(t, log.ActualCost, got.ActualCost)
		})
	}
}
