package repository

import (
	"context"
	"encoding/json"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

// Use the anchor's database timestamp (including microseconds) for both cutoffs.
const recentUsagePeersSQL = `
SELECT COALESCE((
  SELECT json_agg(p ORDER BY p.created_at DESC, p.id DESC) FROM (
    SELECT u.id, u.created_at, u.first_token_ms, COALESCE(u.retry_count,0) AS retry_count,
           COALESCE(u.retry_duration_ms,0) AS retry_duration_ms
    FROM usage_logs u
    WHERE u.created_at >= a.created_at - interval '24 hours'
      AND (u.created_at, u.id) < (a.created_at, a.id)
      AND u.group_id IS NOT DISTINCT FROM a.group_id
      AND COALESCE(NULLIF(u.requested_model,''),u.model) = COALESCE(NULLIF(a.requested_model,''),a.model)
      AND COALESCE(NULLIF(u.request_type,0), CASE WHEN u.openai_ws_mode THEN 3 WHEN u.stream THEN 2 ELSE 1 END)
        = COALESCE(NULLIF(a.request_type,0), CASE WHEN a.openai_ws_mode THEN 3 WHEN a.stream THEN 2 ELSE 1 END)
    ORDER BY u.created_at DESC, u.id DESC LIMIT 20
  ) p
), '[]'::json) FROM usage_logs a WHERE a.id=$1`

func (r *usageLogRepository) RecentUsagePeers(ctx context.Context, id int64) ([]service.UsagePeer, error) {
	var raw []byte
	if err := scanSingleRow(ctx, r.sql, recentUsagePeersSQL, []any{id}, &raw); err != nil {
		return nil, err
	}
	var rows []service.UsagePeer
	err := json.Unmarshal(raw, &rows)
	return rows, err
}
