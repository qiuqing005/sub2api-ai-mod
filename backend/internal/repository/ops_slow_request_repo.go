package repository

import (
	"context"
	"database/sql"
	"errors"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

func (r *opsRepository) InsertSlowRequestDiagnostic(ctx context.Context, entry *service.OpsSlowRequestDiagnostic) error {
	_, err := r.db.ExecContext(ctx, `INSERT INTO ops_slow_request_diagnostics
		(request_id,client_request_id,created_at,expires_at,body_bytes,body_status,body_gzip,metadata)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8::jsonb)`, entry.RequestID, entry.ClientRequestID,
		entry.CreatedAt, entry.ExpiresAt, entry.BodyBytes, entry.BodyStatus, entry.BodyGZIP, string(entry.Metadata))
	if err != nil {
		return err
	}
	return r.trimSlowRequestDiagnostics(ctx)
}

func (r *opsRepository) GetSlowRequestDiagnostic(ctx context.Context, id string) (*service.OpsSlowRequestDiagnostic, error) {
	entry := &service.OpsSlowRequestDiagnostic{}
	err := r.db.QueryRowContext(ctx, `SELECT id,request_id,client_request_id,created_at,expires_at,
		body_bytes,body_status,body_gzip,metadata FROM ops_slow_request_diagnostics
		WHERE (request_id=$1 OR client_request_id=$1) AND expires_at>NOW() ORDER BY id DESC LIMIT 1`, id).
		Scan(&entry.ID, &entry.RequestID, &entry.ClientRequestID, &entry.CreatedAt, &entry.ExpiresAt,
			&entry.BodyBytes, &entry.BodyStatus, &entry.BodyGZIP, &entry.Metadata)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, service.ErrSlowRequestDiagnosticNotFound
	}
	return entry, err
}

func (r *opsRepository) CleanupSlowRequestDiagnostics(ctx context.Context) error {
	// Independent bounded deletes keep billing tables and ongoing requests untouched.
	_, err := r.db.ExecContext(ctx, `DELETE FROM ops_slow_request_diagnostics WHERE id IN (
		SELECT id FROM ops_slow_request_diagnostics WHERE expires_at<=NOW()
		ORDER BY expires_at LIMIT 128 FOR UPDATE SKIP LOCKED)`)
	if err != nil {
		return err
	}
	return r.trimSlowRequestDiagnostics(ctx)
}

func (r *opsRepository) trimSlowRequestDiagnostics(ctx context.Context) error {
	_, err := r.db.ExecContext(ctx, `DELETE FROM ops_slow_request_diagnostics WHERE id IN (
		SELECT id FROM ops_slow_request_diagnostics ORDER BY id DESC OFFSET 1000 LIMIT 128)`)
	return err
}
