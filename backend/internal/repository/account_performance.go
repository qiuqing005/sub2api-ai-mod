package repository

import (
	"context"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"time"
)

// Traffic samples are joined only on drill-down. The ranking never scans
// traffic JSON, and errors without a corresponding success stay visible.
const performanceSQL = `WITH totals AS (
 SELECT account_id,COALESCE(NULLIF(requested_model,''),model) AS model,
 count(*) AS requests,count(*) FILTER(WHERE stream AND first_token_ms BETWEEN 0 AND duration_ms AND output_tokens>=2) AS samples,
 percentile_cont(ARRAY[.50,.95,.99]) WITHIN GROUP(ORDER BY first_token_ms)
 FILTER(WHERE stream AND first_token_ms BETWEEN 0 AND duration_ms AND output_tokens>=2) AS latency,
 (sum(output_tokens-1) FILTER (WHERE stream AND first_token_ms>=0 AND duration_ms>first_token_ms AND output_tokens>=2))::float8*1000 /
 NULLIF(sum(duration_ms::bigint-first_token_ms) FILTER (WHERE stream AND first_token_ms>=0 AND duration_ms>first_token_ms AND output_tokens>=2),0) AS tps,
 sum(cache_read_tokens)::float8*100/NULLIF(sum(input_tokens::bigint+cache_read_tokens+cache_creation_tokens),0) AS cache,
 count(*) FILTER(WHERE retry_count>0) AS retries
 FROM usage_logs WHERE created_at>=$1 AND account_id>0 AND ($2='' OR COALESCE(NULLIF(requested_model,''),model)=$2)
 GROUP BY 1,2
), failures AS (
 SELECT account_id,model,count(*) AS n FROM ops_error_logs
 WHERE created_at>=$1 AND account_id>0 AND model IS NOT NULL AND error_owner='provider'
 AND NOT is_count_tokens AND NOT is_business_limited AND status_code>=400 AND ($2='' OR model=$2)
 GROUP BY 1,2
)
SELECT account_id,COALESCE(a.name,''),x.model,COALESCE(requests,0),COALESCE(samples,0),
 latency[1],latency[2],latency[3],tps,cache,COALESCE(retries,0),COALESCE(n,0)
FROM (SELECT * FROM totals FULL JOIN failures USING(account_id,model)) x
LEFT JOIN accounts a ON a.id=x.account_id
ORDER BY latency[2] DESC NULLS LAST,n DESC NULLS LAST,account_id,x.model LIMIT 500`

const slowSamplesSQL = `WITH slow AS (
 SELECT id,created_at,first_token_ms,retry_duration_ms,user_id,api_key_id,request_id
 FROM usage_logs WHERE created_at>=$1 AND account_id=$2 AND stream AND first_token_ms BETWEEN 0 AND duration_ms AND output_tokens>=2
 AND COALESCE(NULLIF(requested_model,''),model)=$3
 ORDER BY first_token_ms DESC,id DESC LIMIT 20
)
SELECT s.id,s.created_at,s.first_token_ms,s.retry_duration_ms,
 (m->>'body_read_ms')::bigint, CASE WHEN m ? 'user_wait_ms' OR m ? 'account_wait_ms' THEN
 COALESCE((m->>'user_wait_ms')::bigint,0)+COALESCE((m->>'account_wait_ms')::bigint,0) END,
 (m->>'headers_ms')::bigint,(m->>'first_visible_ms')::bigint
FROM slow s LEFT JOIN LATERAL (
 SELECT (array_agg(connection_metrics))[1] AS m FROM (
 SELECT connection_metrics FROM user_traffic_events e
 WHERE s.request_id LIKE 'client:%' AND e.request_id<>'' AND e.request_id=substr(s.request_id,8)
 AND e.user_id=s.user_id AND e.api_key_id=s.api_key_id
 AND e.started_at>=(SELECT retained_from FROM user_traffic_retention WHERE singleton)
 LIMIT 2) candidates HAVING count(*)=1
) matched ON true ORDER BY s.first_token_ms DESC,s.id DESC`

func (r *usageLogRepository) Performance(ctx context.Context, since time.Time, account int64, model string) (service.PerformanceReport, error) {
	var out service.PerformanceReport
	if account > 0 {
		rows, err := r.sql.QueryContext(ctx, slowSamplesSQL, since, account, model)
		if err != nil {
			return out, err
		}
		defer rows.Close()
		for rows.Next() {
			var v service.SlowSample
			if err = rows.Scan(&v.ID, &v.CreatedAt, &v.First, &v.Retry, &v.Body, &v.Queue, &v.Headers, &v.Visible); err != nil {
				return out, err
			}
			out.Slow = append(out.Slow, v)
		}
		return out, rows.Err()
	}
	rows, err := r.sql.QueryContext(ctx, performanceSQL, since, model)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var v service.AccountPerformance
		if err = rows.Scan(&v.ID, &v.Name, &v.Model, &v.Requests, &v.Samples, &v.P50, &v.P95, &v.P99, &v.TPS, &v.Cache, &v.Retries, &v.UpstreamErrors); err != nil {
			return out, err
		}
		out.Rows = append(out.Rows, v)
	}
	return out, rows.Err()
}
