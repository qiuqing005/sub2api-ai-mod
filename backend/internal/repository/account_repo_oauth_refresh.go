package repository

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

var (
	_ service.OAuthRefreshFailureRepository  = (*accountRepository)(nil)
	_ service.OAuthRefreshCooldownRepository = (*accountRepository)(nil)
)

func (r *accountRepository) SetOAuthRefreshFailureIfUnchanged(ctx context.Context, attempted *service.Account, until *time.Time, reason string) (bool, error) {
	if until == nil {
		return r.mutateOAuthRefreshState(ctx, attempted,
			`status = $10, error_message = $11, schedulable = FALSE`, "",
			service.StatusError, reason)
	}
	// Do not replace even a shorter unrelated pause with a refresh-owned one.
	return r.mutateOAuthRefreshState(ctx, attempted,
		`temp_unschedulable_until = $10, temp_unschedulable_reason = $11`,
		`AND (a.temp_unschedulable_until IS NULL OR a.temp_unschedulable_until <= NOW())`,
		*until, reason)
}

func (r *accountRepository) ClearOAuthRefreshCooldownIfUnchanged(ctx context.Context, expected *service.Account) (bool, error) {
	if expected == nil || expected.TempUnschedulableUntil == nil || expected.TempUnschedulableReason == "" {
		return false, nil
	}
	return r.mutateOAuthRefreshState(ctx, expected,
		`temp_unschedulable_until = NULL, temp_unschedulable_reason = NULL`,
		`AND a.temp_unschedulable_until = $10 AND a.temp_unschedulable_reason = $11`,
		*expected.TempUnschedulableUntil, expected.TempUnschedulableReason)
}

// Only the fixed SET and WHERE fragments above are interpolated. Lock the
// matched proxy revision so an in-place proxy repair cannot race the write.
func (r *accountRepository) mutateOAuthRefreshState(ctx context.Context, expected *service.Account, set, guard string, value any, reason string) (bool, error) {
	if r == nil || r.sql == nil {
		return false, errors.New("account repository SQL executor is not configured")
	}
	if expected == nil || !expected.IsOAuth() || expected.IsCredentialShadow() || !expected.IsActive() {
		return false, nil
	}
	var proxyStatus string
	var proxyUpdatedAt time.Time
	if expected.ProxyID != nil {
		if expected.Proxy == nil || expected.Proxy.ID != *expected.ProxyID {
			return false, nil
		}
		proxyStatus, proxyUpdatedAt = expected.Proxy.Status, expected.Proxy.UpdatedAt
	}
	credentials, err := json.Marshal(normalizeJSONMap(expected.Credentials))
	if err != nil {
		return false, err
	}
	result, err := r.sql.ExecContext(ctx, `
		WITH updated AS (
			UPDATE accounts AS a
			SET `+set+`, updated_at = NOW()
			WHERE a.id = $1 AND a.deleted_at IS NULL AND a.parent_account_id IS NULL
				AND a.platform = $2 AND a.type = $3 AND a.status = $4
				AND a.credentials = $5::jsonb
				AND a.proxy_id IS NOT DISTINCT FROM $6::bigint
				AND ($6::bigint IS NULL OR EXISTS (
					SELECT 1 FROM proxies p
					WHERE p.id = $6 AND p.deleted_at IS NULL
						AND p.status = $7 AND p.updated_at = $8
					FOR SHARE
				))
				`+guard+`
			RETURNING a.id
		)
		INSERT INTO scheduler_outbox (event_type, account_id, group_id, payload)
		SELECT $9, updated.id, NULL, NULL FROM updated
	`, expected.ID, expected.Platform, expected.Type, service.StatusActive, string(credentials),
		expected.ProxyID, proxyStatus, proxyUpdatedAt, service.SchedulerOutboxEventAccountChanged, value, reason)
	if err != nil {
		return false, err
	}
	affected, err := result.RowsAffected()
	if err != nil || affected == 0 {
		return false, err
	}
	r.syncSchedulerAccountSnapshotDetached(ctx, expected.ID)
	return true, nil
}
