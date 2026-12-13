//go:build unit

package repository

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func testFableQuotaSamplePostgres(t *testing.T, ctx context.Context, db *sql.DB) {
	var id int64
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO accounts(name,platform,type) VALUES ('Fable QA','anthropic','oauth') RETURNING id`).Scan(&id))
	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	repo := &accountRepository{client: client}
	sampled := time.Now().UTC().Truncate(time.Microsecond)
	reset := sampled.Add(48 * time.Hour)
	update := func(at time.Time, percent float64) {
		t.Helper()
		require.NoError(t, repo.UpdateExtra(ctx, id, map[string]any{
			service.AnthropicFableQuotaSampleKey: map[string]any{"sampled_us": at.UnixMicro(), "percent": percent, "reset_us": reset.UnixMicro()},
			"passive_usage_7d_oi_utilization":    percent / 100, "passive_usage_7d_oi_reset": reset.Unix(),
			"passive_usage_7d_utilization": 0.5,
		}))
	}
	update(sampled, 20)
	update(sampled.Add(-time.Hour), 60)
	account, err := repo.GetByID(ctx, id)
	require.NoError(t, err)
	require.Equal(t, 20., account.Extra[service.AnthropicFableQuotaSampleKey].(map[string]any)["percent"])
	require.Equal(t, 0.2, account.Extra["passive_usage_7d_oi_utilization"])

	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `CREATE TEMP TABLE usage_logs (
		id serial, account_id bigint, model text, upstream_model text, created_at timestamptz,
		input_tokens int default 1, output_tokens int default 0, cache_creation_tokens int default 0,
		cache_read_tokens int default 0, account_stats_cost numeric, total_cost numeric default 1,
		account_rate_multiplier numeric default 1, actual_cost numeric default 1) ON COMMIT DROP`)
	require.NoError(t, err)
	start := reset.Add(-7 * 24 * time.Hour)
	_, err = tx.ExecContext(ctx, `INSERT INTO usage_logs(account_id,model,upstream_model,created_at,account_stats_cost) VALUES
		($1,'client-alias','claude-fable-test',$2,10), ($1,'claude-fable-test',NULL,$3,20),
		($1,'claude-fable-test',NULL,$3::timestamptz + interval '1 microsecond',999),
		($1,'claude-fable-test',NULL,$2::timestamptz - interval '1 microsecond',999),
		($1,'claude-fable-test','claude-sonnet-test',$3,999), ($1::bigint+1,'claude-fable-test',NULL,$3,999)`, id, start, sampled)
	require.NoError(t, err)
	stats, err := (&usageLogRepository{sql: tx}).GetQuotaWindowStats(ctx, []int64{id}, []service.QuotaStatsWindow{{
		Key: "fable", StartAt: start, EndAt: sampled, ModelPrefix: "claude-fable-",
	}})
	require.NoError(t, err)
	require.EqualValues(t, 2, stats["fable"].Requests)
	require.Equal(t, 30., stats["fable"].Cost)
	_, err = tx.ExecContext(ctx, `UPDATE usage_logs SET input_tokens = 1500000000, cache_read_tokens = 750000000 WHERE account_stats_cost = 10`)
	require.NoError(t, err)
	stats, err = (&usageLogRepository{sql: tx}).GetQuotaWindowStats(ctx, []int64{id}, []service.QuotaStatsWindow{{
		Key: "fable", StartAt: start, EndAt: sampled, ModelPrefix: "claude-fable-",
	}})
	require.NoError(t, err)
	require.EqualValues(t, 2250000001, stats["fable"].Tokens)
	require.Equal(t, 30., stats["fable"].Cost)
}
