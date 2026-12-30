package repository

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/lib/pq"
)

// GetQuotaWindowStats uses the same account-price expression as the existing
// quota UI, but caps costs at the time the upstream utilization was observed.
func (r *usageLogRepository) GetQuotaWindowStats(ctx context.Context, accountIDs []int64, windows []service.QuotaStatsWindow) (map[string]*service.WindowStats, error) {
	if len(accountIDs) == 0 || len(accountIDs) > 1000 || !service.ValidQuotaStatsWindows(windows) {
		return nil, fmt.Errorf("invalid quota statistics windows")
	}
	raw, err := json.Marshal(windows)
	if err != nil {
		return nil, err
	}
	// Per-window bounds alone may materialize the account's entire history
	// before the join. Give the account/created_at index constant bounds too.
	start, end := windows[0].StartAt, windows[0].EndAt
	for _, window := range windows[1:] {
		if window.StartAt.Before(start) {
			start = window.StartAt
		}
		if window.EndAt.After(end) {
			end = window.EndAt
		}
	}
	const query = `WITH windows AS (
		SELECT * FROM jsonb_to_recordset($2::jsonb)
		AS w(key text, start_at timestamptz, end_at timestamptz, models text[], model_prefix text)
	)
	SELECT w.key, COUNT(u.id),
		COALESCE(SUM(u.input_tokens::bigint + u.output_tokens + u.cache_creation_tokens + u.cache_read_tokens), 0),
		COALESCE(SUM(COALESCE(u.account_stats_cost, u.total_cost) * COALESCE(u.account_rate_multiplier, 1)), 0),
		COALESCE(SUM(u.total_cost), 0), COALESCE(SUM(u.actual_cost), 0)
	FROM windows w LEFT JOIN usage_logs u ON u.account_id = ANY($1)
		AND u.created_at >= $3 AND u.created_at <= $4
		AND u.created_at >= w.start_at AND u.created_at <= w.end_at
		AND (COALESCE(cardinality(w.models), 0) = 0 OR COALESCE(NULLIF(u.upstream_model, ''), u.model) = ANY(w.models))
		AND (COALESCE(w.model_prefix, '') = '' OR starts_with(COALESCE(NULLIF(u.upstream_model, ''), u.model), w.model_prefix))
	GROUP BY w.key`
	rows, err := r.sql.QueryContext(ctx, query, pq.Array(accountIDs), string(raw), start, end)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make(map[string]*service.WindowStats, len(windows))
	for rows.Next() {
		var key string
		stats := &service.WindowStats{}
		if err := rows.Scan(&key, &stats.Requests, &stats.Tokens, &stats.Cost, &stats.StandardCost, &stats.UserCost); err != nil {
			return nil, err
		}
		result[key] = stats
	}
	return result, rows.Err()
}
