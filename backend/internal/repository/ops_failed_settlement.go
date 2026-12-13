package repository

import (
	"context"
	"database/sql"
	"errors"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

func (r *opsRepository) FailedRequestSettlement(ctx context.Context, userID, keyID int64, requestID string) (*service.FailedRequestSettlement, error) {
	var receipt service.FailedRequestSettlement
	err := r.db.QueryRowContext(ctx, `SELECT min(balance_usd)::text, min(subscription_usd)::text
		FROM (SELECT balance_usd,subscription_usd FROM q_failed_request_settlements
		  WHERE user_id=$1 AND api_key_id=$2 AND correlation_id=$3 LIMIT 2) AS observed
		HAVING count(*)=1`,
		userID, keyID, requestID).Scan(&receipt.BalanceUSD, &receipt.SubscriptionUSD)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &receipt, nil
}
