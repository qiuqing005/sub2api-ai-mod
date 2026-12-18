package repository

import (
	"context"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

const performanceModel = `COALESCE(NULLIF(BTRIM(requested_model),''),model)`
const performanceText = `COALESCE(image_count,0)=0 AND COALESCE(image_output_tokens,0)=0
 AND COALESCE(billing_mode,'')<>'image' AND COALESCE(request_type,0) IN (0,1,2,3,4)`
const performanceFirst = `stream AND first_token_ms BETWEEN 0 AND duration_ms AND output_tokens>=2 AND ` + performanceText

// Keep the original requested-model rows. Mixed upstream models cannot be used
// for peer comparisons. TPS uses complete durations, including first-token time.
// Only a unique retained traffic outcome identifies an interrupted stream.
// An ops row can supply attribution when no usage row was written.
const performanceSQL = `WITH logs AS (
 SELECT account_id,` + performanceModel + ` AS model,
 COALESCE(NULLIF(BTRIM(upstream_response_model),''),NULLIF(BTRIM(upstream_model),''),model) AS effective,
 user_id,api_key_id,request_id,stream,first_token_ms,duration_ms,output_tokens,retry_count,
 ` + performanceFirst + ` AS has_first,
 output_tokens>0 AND duration_ms>0 AND ` + performanceText + ` AS has_tps,
 cache_read_tokens,CASE WHEN input_tokens>=0 AND cache_creation_tokens>=0 AND cache_read_tokens>=0
 THEN input_tokens::bigint+cache_read_tokens+cache_creation_tokens END AS input_total
 FROM usage_logs WHERE created_at>=$1 AND created_at<=statement_timestamp() AND account_id>0
 AND ($2='' OR ` + performanceModel + `=$2)
), totals AS (
 SELECT account_id,model,CASE WHEN min(effective)=max(effective) THEN min(effective) END AS effective,
 count(*) AS requests,count(*) FILTER(WHERE has_first) AS samples,
 percentile_cont(ARRAY[.50,.95,.99]) WITHIN GROUP(ORDER BY first_token_ms) FILTER(WHERE has_first) AS latency,
 (sum(output_tokens) FILTER(WHERE has_tps))::float8*1000/NULLIF(sum(duration_ms) FILTER(WHERE has_tps),0) AS tps,
 count(*) FILTER(WHERE has_tps) AS tps_samples,
 (sum(cache_read_tokens) FILTER(WHERE input_total>0))::float8*100/NULLIF(sum(input_total),0) AS cache,
 count(*) FILTER(WHERE input_total>0) AS cache_samples,count(*) FILTER(WHERE retry_count>0) AS retries
 FROM logs GROUP BY 1,2
), errors AS (
 SELECT account_id,` + performanceModel + ` AS model,user_id,api_key_id,client_request_id,stream,status_code
 FROM ops_error_logs WHERE created_at>=$1 AND created_at<=statement_timestamp()
 AND account_id>0 AND ` + performanceModel + ` IS NOT NULL AND error_owner='provider'
 AND NOT is_count_tokens AND NOT is_business_limited
), failures AS (
 SELECT account_id,model,count(*) AS n FROM errors WHERE status_code>=400 AND ($2='' OR model=$2) GROUP BY 1,2
), candidates AS (
 SELECT account_id,model,user_id,api_key_id,substr(request_id,8) AS rid,true AS logged
 FROM logs WHERE stream AND request_id LIKE 'client:_%'
 UNION ALL
 SELECT min(e.account_id),min(e.model),e.user_id,e.api_key_id,e.client_request_id,false
 FROM errors e WHERE e.stream AND e.client_request_id<>''
 AND NOT EXISTS (SELECT 1 FROM usage_logs u WHERE u.api_key_id=e.api_key_id AND u.request_id='client:'||e.client_request_id)
 GROUP BY e.user_id,e.api_key_id,e.client_request_id
 HAVING min(e.account_id)=max(e.account_id) AND min(e.model)=max(e.model) AND ($2='' OR min(e.model)=$2)
), observations AS (
 SELECT c.account_id,c.model,count(*) AS streams,count(*) FILTER(WHERE o.outcome='stream_error') AS interruptions
 FROM candidates c JOIN LATERAL (
   SELECT min(outcome) AS outcome FROM (
     SELECT outcome FROM user_traffic_events t WHERE t.request_id<>'' AND t.request_id=c.rid
       AND t.user_id=c.user_id AND t.api_key_id=c.api_key_id
       AND t.started_at >= (SELECT retained_from FROM user_traffic_retention WHERE singleton)
     LIMIT 2
   ) matched HAVING count(*)=1
 ) o ON o.outcome='stream_error' OR (c.logged AND o.outcome='completed')
 GROUP BY 1,2
)
SELECT account_id,COALESCE(a.name,''),x.model,effective,COALESCE(requests,0),COALESCE(samples,0),
 latency[1],latency[2],latency[3],tps,COALESCE(tps_samples,0),cache,COALESCE(cache_samples,0),
 COALESCE(retries,0),COALESCE(n,0),COALESCE(streams,0),COALESCE(interruptions,0)
FROM (SELECT * FROM totals FULL JOIN failures USING(account_id,model) FULL JOIN observations USING(account_id,model)) x
LEFT JOIN accounts a ON a.id=x.account_id
ORDER BY latency[2] DESC NULLS LAST,n DESC NULLS LAST,account_id,x.model LIMIT 500`

const slowSamplesSQL = `WITH slow AS (
 SELECT id,created_at,first_token_ms,retry_duration_ms,user_id,api_key_id,request_id
 FROM usage_logs WHERE created_at>=$1 AND created_at<=statement_timestamp() AND account_id=$2 AND ` + performanceFirst + `
 AND ` + performanceModel + `=$3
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
		if err = rows.Scan(&v.ID, &v.Name, &v.Model, &v.EffectiveModel, &v.Requests, &v.Samples,
			&v.P50, &v.P95, &v.P99, &v.TPS, &v.TPSSamples, &v.Cache, &v.CacheSamples,
			&v.Retries, &v.UpstreamErrors, &v.Streams, &v.Interruptions); err != nil {
			return out, err
		}
		out.Rows = append(out.Rows, v)
	}
	return out, rows.Err()
}
