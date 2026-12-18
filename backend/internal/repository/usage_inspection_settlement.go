package repository

import (
	"context"
	"database/sql"
	"errors"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

// Match the exact primary key written by billing. Compare decimal amounts
// in PostgreSQL so rounding a display value cannot change the verdict.
func (r *usageLogRepository) UsageInspectionSettlement(ctx context.Context, id int64) (*service.UsageInspectionSettlement, error) {
	const query = `
	SELECT balance_usd::text, subscription_usd::text,
	 CASE WHEN balance_usd < 0 OR subscription_usd < 0 THEN 'pending'
	      WHEN balance_usd + subscription_usd = 0 THEN 'unbilled'
	      WHEN balance_usd + subscription_usd <> round(u.actual_cost::numeric, 8) THEN 'pending'
	      WHEN s.partial_delivery IS TRUE THEN 'partial'
	      WHEN s.partial_delivery IS FALSE THEN 'full'
	      ELSE 'pending' END
	FROM usage_logs u JOIN q_failed_request_settlements s
	  ON (s.user_id,s.api_key_id,s.request_id)=(u.user_id,u.api_key_id,u.request_id)
	WHERE u.id=$1 AND u.request_id <> ''`
	var result service.UsageInspectionSettlement
	err := scanSingleRow(ctx, r.sql, query, []any{id}, &result.BalanceUSD, &result.SubscriptionUSD, &result.Status)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &result, nil
}
