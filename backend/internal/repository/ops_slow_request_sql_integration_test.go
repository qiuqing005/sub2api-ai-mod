package repository

import (
	"bytes"
	"compress/gzip"
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/migrations"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

func TestOpsSlowRequestSQLIntegration(t *testing.T) {
	dsn := os.Getenv("OPS_SLOW_REQUEST_TEST_DSN")
	if dsn == "" {
		t.Skip("isolated OPS_SLOW_REQUEST_TEST_DSN required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	db, err := sql.Open("postgres", dsn)
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	defer db.Close()
	var database string
	require.NoError(t, db.QueryRowContext(ctx, "SELECT current_database()").Scan(&database))
	require.Equal(t, "sub2api_ttft_qa", database, "never run this test against the application database")
	schema := pq.QuoteIdentifier(newIntegrationSchema(t))
	_, err = db.ExecContext(ctx, "CREATE SCHEMA "+schema)
	require.NoError(t, err)
	defer db.ExecContext(context.Background(), "DROP SCHEMA "+schema+" CASCADE")
	_, err = db.ExecContext(ctx, "SET search_path TO "+schema)
	require.NoError(t, err)
	migration, err := migrations.FS.ReadFile("252_ops_slow_request_diagnostics.sql")
	require.NoError(t, err)
	for range 2 {
		_, err = db.ExecContext(ctx, string(migration))
		require.NoError(t, err, "migration must be idempotent")
	}

	repo := &opsRepository{db: db}
	body := `{"input":"` + strings.Repeat("original prompt ", 20000) + `END","max_tokens":128000}`
	var compressed bytes.Buffer
	writer := gzip.NewWriter(&compressed)
	_, err = writer.Write([]byte(body))
	require.NoError(t, err)
	require.NoError(t, writer.Close())
	entry := &service.OpsSlowRequestDiagnostic{
		RequestID: "server-slow", ClientRequestID: "client-slow", CreatedAt: time.Now(),
		ExpiresAt: time.Now().Add(7 * 24 * time.Hour), BodyBytes: int64(len(body)),
		BodyStatus: "captured_credentials_redacted", BodyGZIP: compressed.Bytes(), Metadata: json.RawMessage(`{"first_text_ms":18000}`),
	}
	require.NoError(t, repo.InsertSlowRequestDiagnostic(ctx, entry))
	for _, id := range []string{entry.RequestID, entry.ClientRequestID} {
		stored, err := repo.GetSlowRequestDiagnostic(ctx, id)
		require.NoError(t, err)
		require.Equal(t, entry.BodyGZIP, stored.BodyGZIP)
		require.JSONEq(t, string(entry.Metadata), string(stored.Metadata))
	}
	svc := service.NewOpsService(repo, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	decoded, err := svc.GetSlowRequestDiagnostic(ctx, "client:client-slow")
	require.NoError(t, err)
	require.Equal(t, body, string(decoded.RequestBody))

	_, err = db.ExecContext(ctx, `INSERT INTO ops_slow_request_diagnostics
		(request_id,created_at,expires_at,body_bytes,body_status,metadata)
		SELECT 'expired-'||i, NOW()-INTERVAL '8 days',NOW()-INTERVAL '1 day',0,'omitted_incomplete_body','{}'
		FROM generate_series(1,129) i`)
	require.NoError(t, err)
	_, err = repo.GetSlowRequestDiagnostic(ctx, "expired-1")
	require.ErrorIs(t, err, service.ErrSlowRequestDiagnosticNotFound)
	require.NoError(t, repo.CleanupSlowRequestDiagnostics(ctx))
	var count int
	require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*) FROM ops_slow_request_diagnostics WHERE expires_at<=NOW()").Scan(&count))
	require.Equal(t, 1, count, "one cleanup must delete at most 128 expired rows")
	require.NoError(t, repo.CleanupSlowRequestDiagnostics(ctx))
	require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*) FROM ops_slow_request_diagnostics").Scan(&count))
	require.Equal(t, 1, count, "unexpired request must survive TTL cleanup")

	_, err = db.ExecContext(ctx, `INSERT INTO ops_slow_request_diagnostics
		(request_id,created_at,expires_at,body_bytes,body_status,metadata)
		SELECT 'rolling-'||i,NOW(),NOW()+INTERVAL '7 days',0,'omitted_incomplete_body','{}'
		FROM generate_series(1,1005) i`)
	require.NoError(t, err)
	require.NoError(t, repo.CleanupSlowRequestDiagnostics(ctx))
	require.NoError(t, db.QueryRowContext(ctx, "SELECT count(*) FROM ops_slow_request_diagnostics").Scan(&count))
	require.Equal(t, 1000, count)
	_, err = repo.GetSlowRequestDiagnostic(ctx, "server-slow")
	require.ErrorIs(t, err, service.ErrSlowRequestDiagnosticNotFound)
	_, err = repo.GetSlowRequestDiagnostic(ctx, "rolling-1005")
	require.NoError(t, err)

	entry.RequestID = "oversize-compressed"
	entry.BodyGZIP = make([]byte, 262145)
	require.Error(t, repo.InsertSlowRequestDiagnostic(ctx, entry), "database must enforce the compressed size cap")
}
