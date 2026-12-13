package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestOpsSlowRequestRepositoryInsertAndBoundedCleanup(t *testing.T) {
	db, mock := newSQLMock(t)
	repo := &opsRepository{db: db}
	created := time.Now()
	entry := &service.OpsSlowRequestDiagnostic{RequestID: "server", ClientRequestID: "client", CreatedAt: created,
		ExpiresAt: created.Add(7 * 24 * time.Hour), BodyBytes: 2, BodyStatus: "captured_credentials_redacted", Metadata: json.RawMessage(`{}`)}
	mock.ExpectExec("INSERT INTO ops_slow_request_diagnostics").
		WithArgs("server", "client", entry.CreatedAt, entry.ExpiresAt, int64(2), entry.BodyStatus, sqlmock.AnyArg(), "{}").
		WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectExec("(?s)DELETE.*OFFSET 1000 LIMIT 128").WillReturnResult(sqlmock.NewResult(0, 1))
	require.NoError(t, repo.InsertSlowRequestDiagnostic(context.Background(), entry))
	mock.ExpectExec("(?s)DELETE.*expires_at<=NOW.*LIMIT 128 FOR UPDATE SKIP LOCKED").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("(?s)DELETE.*OFFSET 1000 LIMIT 128").WillReturnResult(sqlmock.NewResult(0, 1))
	require.NoError(t, repo.CleanupSlowRequestDiagnostics(context.Background()))
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestOpsSlowRequestRepositoryReadIsIndexedAndExpires(t *testing.T) {
	db, mock := newSQLMock(t)
	repo := &opsRepository{db: db}
	mock.ExpectQuery("(?s)WHERE.*request_id=\\$1 OR client_request_id=\\$1.*expires_at>NOW.*LIMIT 1").
		WithArgs("missing").WillReturnError(sql.ErrNoRows)
	_, err := repo.GetSlowRequestDiagnostic(context.Background(), "missing")
	require.ErrorIs(t, err, service.ErrSlowRequestDiagnosticNotFound)
	require.NoError(t, mock.ExpectationsWereMet())
}
