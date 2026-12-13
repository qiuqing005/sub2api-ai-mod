package repository

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/usagestats"
)

// Store the joint dimensions once. A pair of endpoints can then be grouped
// without concatenating labels, and model mapping uses the same source rows.
var groupUsageDimensions = fmt.Sprintf(`
	COALESCE(group_id, 0) AS group_id,
	%s AS requested_model, %s AS upstream_model,
	COALESCE(NULLIF(TRIM(inbound_endpoint), ''), 'unknown') AS inbound_endpoint,
	COALESCE(NULLIF(TRIM(upstream_endpoint), ''), 'unknown') AS upstream_endpoint`,
	resolveModelDimensionExpression(usagestats.ModelSourceRequested),
	resolveModelDimensionExpression(usagestats.ModelSourceUpstream))

const groupAccountCost = `COALESCE(account_stats_cost, total_cost) * COALESCE(account_rate_multiplier, 1)`

// Fill at most one contiguous gap per scheduled tick. This also works when
// the dashboard watermark predates the installation of the hourly tables.
func (r *dashboardAggregationRepository) BackfillGroupHours(ctx context.Context, start, end time.Time) error {
	db, ok := r.sql.(*sql.DB)
	if !ok || !isPostgresDriver(db) || !start.Before(end) {
		return nil
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var from, to sql.NullTime
	err = tx.QueryRowContext(ctx, `WITH missing AS (
		SELECT b FROM generate_series($1::timestamptz, $2::timestamptz - interval '1 hour', interval '1 hour') b
		WHERE NOT EXISTS (SELECT 1 FROM q_group_usage_hours WHERE bucket_start=b)
		ORDER BY b DESC LIMIT 6
	), gaps AS (SELECT b,b+row_number() OVER (ORDER BY b DESC)*interval '1 hour' AS edge FROM missing)
	SELECT min(b),max(b)+interval '1 hour' FROM gaps WHERE edge=(SELECT max(edge) FROM gaps)`,
		start.UTC().Truncate(time.Hour), end.UTC().Truncate(time.Hour)).Scan(&from, &to)
	if err != nil || !from.Valid {
		return err
	}
	repo := newDashboardAggregationRepositoryWithSQL(tx)
	repo.clock = r.clock
	if err := repo.refreshGroupHours(ctx, from.Time, to.Time); err != nil {
		return err
	}
	return tx.Commit()
}

// Called in the dashboard transaction. Delete and replace even if the source
// is now empty (for example, after an admin usage cleanup).
func (r *dashboardAggregationRepository) refreshGroupHours(ctx context.Context, start, end time.Time) error {
	end = end.UTC().Truncate(time.Hour)
	if closed := r.now().UTC().Truncate(time.Hour); end.After(closed) {
		end = closed
	}
	if !start.Before(end) {
		return nil
	}
	if _, err := r.sql.ExecContext(ctx, `DELETE FROM q_group_usage_hours WHERE bucket_start >= $1 AND bucket_start < $2`, start, end); err != nil {
		return err
	}
	if _, err := r.sql.ExecContext(ctx, `INSERT INTO q_group_usage_hours(bucket_start)
		SELECT generate_series($1::timestamptz, $2::timestamptz - interval '1 hour', interval '1 hour')`, start, end); err != nil {
		return err
	}
	_, err := r.sql.ExecContext(ctx, `INSERT INTO q_group_usage_hourly
		(bucket_start, group_id, requested_model, upstream_model, inbound_endpoint, upstream_endpoint,
		 requests, input_tokens, output_tokens, cache_creation_tokens, cache_read_tokens,
		 total_cost, actual_cost, account_cost, duration_sum, duration_count)
		SELECT date_trunc('hour', created_at, 'UTC'), `+groupUsageDimensions+`,
		 COUNT(*), SUM(input_tokens), SUM(output_tokens), SUM(cache_creation_tokens), SUM(cache_read_tokens),
		 SUM(total_cost), SUM(actual_cost), SUM(`+groupAccountCost+`),
		 COALESCE(SUM(duration_ms), 0), COUNT(duration_ms)
		FROM usage_logs WHERE created_at >= $1 AND created_at < $2 GROUP BY 1,2,3,4,5,6`, start, end)
	return err
}

func (r *usageLogRepository) canReadGroupHours(start, end time.Time, user, key, account, group int64,
	model string, mode string, request *int16, stream *bool, billing *int8, mismatch, compact, retries *bool) bool {
	return group > 0 && user == 0 && key == 0 && account == 0 && model == "" && mode == "" &&
		request == nil && stream == nil && billing == nil && mismatch == nil && compact == nil && retries == nil &&
		end.Sub(start) >= time.Hour && isPostgresDriver(r.db)
}

// Use one PostgreSQL snapshot for coverage, rollups and raw ranges. LAG plus
// the final sentinel emits only the gaps, not one raw lookup per covered hour.
func groupUsageSource(allGroups, trend bool) string {
	rawFilter, hourlyFilter, zone := " AND group_id = $3", " AND h.group_id = $3", ""
	if allGroups {
		rawFilter, hourlyFilter = "", ""
	}
	if trend {
		// A UTC bucket may straddle a local hour/day in a fractional-offset zone.
		zone = ` AND EXTRACT(timezone FROM bucket_start)::int % 3600 = 0
			AND EXTRACT(timezone FROM bucket_start + interval '1 hour' - interval '1 microsecond')::int % 3600 = 0`
	}
	return `WITH covered AS MATERIALIZED (
		SELECT bucket_start FROM q_group_usage_hours
		WHERE bucket_start >= $1 AND bucket_start <= $2::timestamptz - interval '1 hour'` + zone + `
	), gaps AS (
		SELECT lag(edge + interval '1 hour', 1, $1::timestamptz) OVER (ORDER BY edge) AS lo, edge AS hi
		FROM (SELECT bucket_start AS edge FROM covered UNION ALL SELECT $2::timestamptz) edges
	), scoped AS (
		SELECT h.bucket_start AS created_at, h.group_id, h.requested_model, h.upstream_model,
			h.inbound_endpoint, h.upstream_endpoint, h.requests, h.input_tokens, h.output_tokens,
			h.cache_creation_tokens, h.cache_read_tokens, h.total_cost, h.actual_cost, h.account_cost,
			h.duration_sum, h.duration_count
		FROM q_group_usage_hourly h JOIN covered c USING (bucket_start)
		WHERE h.bucket_start >= $1 AND h.bucket_start < $2` + hourlyFilter + `
		UNION ALL
		SELECT raw.* FROM gaps CROSS JOIN LATERAL (
			SELECT created_at, ` + groupUsageDimensions + `, 1::bigint AS requests, input_tokens, output_tokens,
				cache_creation_tokens, cache_read_tokens, total_cost, actual_cost, ` + groupAccountCost + ` AS account_cost,
				COALESCE(duration_ms, 0) AS duration_sum, (duration_ms IS NOT NULL)::int AS duration_count
			FROM usage_logs WHERE created_at >= gaps.lo AND created_at < gaps.hi` + rawFilter + ` OFFSET 0
		) raw WHERE gaps.lo < gaps.hi
	) `
}

const groupUsageSums = `SUM(requests) AS requests,
	SUM(input_tokens + output_tokens + cache_creation_tokens + cache_read_tokens) AS total_tokens,
	SUM(total_cost), SUM(actual_cost), SUM(account_cost)`

const groupUsageTokenSums = `SUM(requests), SUM(input_tokens), SUM(output_tokens), SUM(cache_creation_tokens),
	SUM(cache_read_tokens), SUM(input_tokens + output_tokens + cache_creation_tokens + cache_read_tokens) AS total_tokens,
	SUM(total_cost), SUM(actual_cost)`

func groupModelDimension(source string) string {
	switch usagestats.NormalizeModelSource(source) {
	case usagestats.ModelSourceUpstream:
		return "upstream_model"
	case usagestats.ModelSourceMapping:
		return "requested_model || ' -> ' || upstream_model"
	default:
		return "requested_model"
	}
}
