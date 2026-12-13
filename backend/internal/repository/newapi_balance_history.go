package repository

import (
	"context"
	"encoding/json"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

func writeNewAPIBalanceSample(ctx context.Context, db sqlExecutor, a *service.Account, s *service.UpstreamBillingProbeSnapshot) error {
	if !s.NewAPIMode || s.Status == service.UpstreamBillingProbeStatusDeferred {
		return nil
	}
	var reading any
	if s.Status == service.UpstreamBillingProbeStatusOK && s.NewAPI != nil {
		raw, err := json.Marshal(s.NewAPI)
		if err != nil {
			return err
		}
		reading = string(raw)
	}
	_, err := db.ExecContext(ctx, `INSERT INTO q_newapi_balance_history(account_id,binding,observed_at,status,http_status,reason,last_success_at,reading)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8::jsonb) ON CONFLICT DO NOTHING`, a.ID, service.NewAPIBalanceBinding(a), s.LastAttemptAt, s.Status, s.HTTPStatus, s.LastError, s.ReceivedAt, reading)
	if err != nil {
		return err
	}
	// The account row is already locked by the snapshot CAS. Also cap history
	// across previous credentials, not just the currently visible binding.
	_, err = db.ExecContext(ctx, `DELETE FROM q_newapi_balance_history WHERE account_id=$1 AND observed_at <
		(SELECT observed_at FROM q_newapi_balance_history WHERE account_id=$1 ORDER BY observed_at DESC OFFSET 511 LIMIT 1)`, a.ID)
	return err
}

func (r *accountRepository) ListNewAPIBalanceHistory(ctx context.Context, id int64, binding string) ([]service.NewAPIBalanceSample, error) {
	rows, err := r.sql.QueryContext(ctx, `SELECT observed_at,status,http_status,reason,last_success_at,reading
		FROM q_newapi_balance_history WHERE account_id=$1 AND binding=$2 ORDER BY observed_at DESC LIMIT 120`, id, binding)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]service.NewAPIBalanceSample, 0)
	for rows.Next() {
		var s service.NewAPIBalanceSample
		var raw []byte
		if err := rows.Scan(&s.ObservedAt, &s.Status, &s.HTTPStatus, &s.Reason, &s.LastSuccessAt, &raw); err != nil {
			return nil, err
		}
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &s.Reading); err != nil {
				return nil, err
			}
		}
		out = append(out, s)
	}
	return out, rows.Err()
}
