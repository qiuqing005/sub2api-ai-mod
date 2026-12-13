//go:build unit

package repository

import (
	"context"
	"database/sql"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/timezone"
	"github.com/Wei-Shaw/sub2api/internal/pkg/usagestats"
	"github.com/stretchr/testify/require"
)

func TestGroupUsagePostgres(t *testing.T) {
	socket := os.Getenv("SUB2_GROUP_QA_SOCKET")
	if socket == "" {
		t.Skip("run ops/qa_group_usage.sh for isolated PostgreSQL")
	}
	require.Regexp(t, `^/dev/shm/sub2-group\.[a-zA-Z0-9]{8}$`, socket)
	require.NoError(t, timezone.Init("Asia/Shanghai"))
	ctx := context.Background()
	db, err := sql.Open("postgres", "user=group_qa dbname=postgres sslmode=disable host="+socket)
	require.NoError(t, err)
	defer db.Close()
	db.SetMaxOpenConns(1)
	exec := func(stmt string, args ...any) {
		_, err := db.Exec(stmt, args...)
		require.NoError(t, err)
	}
	for _, name := range []string{"034_usage_dashboard_aggregation_tables", "107_add_account_cost_to_dashboard_tables"} {
		b, err := os.ReadFile("../../migrations/" + name + ".sql")
		require.NoError(t, err)
		exec(string(b))
	}
	exec(`SET TIME ZONE 'Asia/Shanghai';
		CREATE TABLE groups(id bigint PRIMARY KEY, name text);
		INSERT INTO groups VALUES(1,'one'), (2,'two');
		CREATE TABLE usage_logs AS SELECT
		'2025-01-01 00:00:00+00'::timestamptz + i * interval '1 second' created_at,
		1::bigint user_id, (CASE WHEN i%5=0 THEN 2 ELSE 1 END)::bigint group_id,
		'base' model, CASE WHEN i%7=0 THEN 'x' ELSE '' END requested_model,
		CASE WHEN i%3=0 THEN 'y' ELSE NULL END upstream_model,
		CASE WHEN i%4=0 THEN NULL ELSE ' /in ' END inbound_endpoint, '/out' upstream_endpoint,
		2 input_tokens, 5 output_tokens, 1 cache_creation_tokens, 3 cache_read_tokens,
		0.025::numeric total_cost, 0.015::numeric actual_cost, 1.75::numeric account_rate_multiplier,
		CASE WHEN i%6=0 THEN 0.012::numeric END account_stats_cost,
		CASE WHEN i%3=0 THEN i END duration_ms, i%3 retry_count
		FROM generate_series(0,86399) i;
		CREATE INDEX on usage_logs(created_at); ANALYZE usage_logs;`)
	for _, name := range []string{"222_group_usage_daily_rollups", "223_group_usage_rollup_timezone", "251_group_usage_rollup_nonblocking_build", "264_q_group_usage_hourly", "264_q_group_usage_hourly"} {
		b, err := os.ReadFile("../../migrations/" + name + ".sql")
		require.NoError(t, err)
		exec(string(b))
	}
	base := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	end := base.Add(24 * time.Hour)
	agg := newDashboardAggregationRepositoryWithSQL(db)
	roll := newUsageLogRepositoryWithSQL(nil, db)
	raw := &usageLogRepository{sql: db}
	require.True(t, isPostgresDriver(roll.db))
	check := func(start, end time.Time) {
		read := func(r *usageLogRepository) []any {
			var result []any
			push := func(v any, err error) { require.NoError(t, err); result = append(result, v) }
			push(r.GetStatsWithFilters(ctx, UsageLogFilters{GroupID: 1, StartTime: &start, EndTime: &end}))
			for _, source := range []string{usagestats.ModelSourceRequested, usagestats.ModelSourceMapping, usagestats.ModelSourceUpstream} {
				push(r.GetModelStatsWithFiltersBySource(ctx, start, end, 0, 0, 0, 1, nil, nil, nil, source))
			}
			push(r.GetUsageTrendWithFilters(ctx, start, end, "hour", 0, 0, 0, 1, "", nil, nil, nil))
			push(r.GetUsageTrendWithFilters(ctx, start, end, "day", 0, 0, 0, 1, "", nil, nil, nil))
			push(r.GetGroupStatsWithFilters(ctx, start, end, 0, 0, 0, 0, nil, nil, nil))
			push(r.GetGroupStatsWithFilters(ctx, start, end, 0, 0, 0, 1, nil, nil, nil))
			push(r.GetEndpointStatsWithFilters(ctx, start, end, 0, 0, 0, 1, "", nil, nil, nil))
			push(r.GetUpstreamEndpointStatsWithFilters(ctx, start, end, 0, 0, 0, 1, "", nil, nil, nil))
			return result
		}
		require.Equal(t, read(raw), read(roll))
	}
	for i := 0; i < 2; i++ {
		require.NoError(t, agg.AggregateRange(ctx, base, end))
	}
	check(base, end)
	var size int
	require.NoError(t, db.QueryRow("SELECT count(*) FROM q_group_usage_hourly").Scan(&size))
	require.Positive(t, size)
	require.Less(t, size, 1000)
	t.Logf("86400 source rows -> %d group rows", size)
	var plan string
	require.NoError(t, db.QueryRow(`EXPLAIN (ANALYZE, FORMAT JSON) `+groupUsageSource(false, false)+`SELECT sum(requests) FROM scoped`, base, end, 1).Scan(&plan))
	require.Contains(t, plan, `"Relation Name": "usage_logs"`)
	require.Contains(t, strings.SplitN(plan, `"Relation Name": "usage_logs"`, 2)[1], `"Actual Loops": 0`)
	exec("INSERT INTO usage_logs SELECT * FROM usage_logs WHERE created_at=$1", base.Add(3*time.Hour))
	exec("UPDATE usage_logs SET total_cost=1.2345 WHERE created_at=$1", base.Add(6*time.Hour))
	check(base.Add(11*time.Minute), end.Add(-5*time.Second))
	exec(`SET TIME ZONE 'Asia/Kolkata'`)
	check(base, end)
	exec("DELETE FROM usage_logs WHERE created_at < $1", base.Add(2*time.Hour))
	check(base, end)
	retried := true
	f := UsageLogFilters{GroupID: 1, StartTime: &base, EndTime: &end, HasRetries: &retried}
	a, err := raw.GetStatsWithFilters(ctx, f)
	require.NoError(t, err)
	b, err := roll.GetStatsWithFilters(ctx, f)
	require.NoError(t, err)
	require.Equal(t, a, b)
	require.NoError(t, agg.RecomputeRange(ctx, base, base.Add(2*time.Hour)))
	check(base, end)
	require.NoError(t, agg.CleanupAggregates(ctx, end, end))
	require.NoError(t, db.QueryRow("SELECT count(*) FROM q_group_usage_hourly").Scan(&size))
	require.Zero(t, size)
	check(base, end)
	require.NoError(t, agg.BackfillGroupHours(ctx, base, end))
	require.NoError(t, db.QueryRow("SELECT count(*) FROM q_group_usage_hours").Scan(&size))
	require.Equal(t, 6, size)
	check(base, end)
}
