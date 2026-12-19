//go:build unit

package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/payment"
	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

// The launcher creates a fresh PostgreSQL cluster reachable only via a private
// Unix socket. Never accept an application DSN for this migration/finance test.
func TestForkSettlementPostgres(t *testing.T) {
	socket := os.Getenv("SUB2API_FORK_QA_SOCKET")
	if socket == "" {
		t.Skip("requires disposable PostgreSQL socket")
	}
	require.Equal(t, "/dev/shm", filepath.Dir(socket))
	require.True(t, strings.HasPrefix(filepath.Base(socket), "sub2api-fork-qa."))
	target := url.URL{Scheme: "postgres", User: url.User("release_qa"), Path: "/fork_qa",
		RawQuery: url.Values{"host": {socket}, "sslmode": {"disable"}}.Encode()}
	db, err := sql.Open("postgres", target.String())
	require.NoError(t, err)
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	var fresh bool
	require.NoError(t, db.QueryRowContext(ctx, `SELECT current_database()='fork_qa' AND current_user='release_qa' AND inet_server_addr() IS NULL AND to_regclass('public.users') IS NULL`).Scan(&fresh))
	require.True(t, fresh, "refusing to modify any existing application database")
	require.NoError(t, ApplyMigrations(ctx, db))
	require.NoError(t, ApplyMigrations(ctx, db))
	seed := func(query string, args ...any) int64 {
		t.Helper()
		var id int64
		require.NoError(t, db.QueryRowContext(ctx, query, args...).Scan(&id))
		return id
	}
	g := seed(`INSERT INTO groups (name) VALUES ('qa-history') RETURNING id`)
	u := seed(`INSERT INTO users (email,password_hash,balance) VALUES ('fixture@example.invalid','unused',10) RETURNING id`)
	a := seed(`INSERT INTO accounts(name,platform,type) VALUES ('qa','gemini','apikey') RETURNING id`)
	k := seed(`INSERT INTO api_keys(user_id,group_id,key,name) VALUES ($1,$2,'local-only','fixture') RETURNING id`, u, g)
	t.Run("subject-scoped balance alerts", func(t *testing.T) { testNewAPIBalanceAlerts(t, ctx, db) })
	t.Run("session cache diagnosis against migrated schema", func(t *testing.T) {
		tx, err := db.BeginTx(ctx, nil)
		require.NoError(t, err)
		defer tx.Rollback()
		var lastID int64
		require.NoError(t, tx.QueryRowContext(ctx, `WITH added AS (
			INSERT INTO usage_logs(user_id,api_key_id,account_id,group_id,model,created_at,session_id,input_tokens,cache_read_tokens)
			VALUES ($1,$2,$3,$4,'local-test',now()-interval '30 seconds','qa-session',15,85),
			       ($1,$2,$3,$4,'local-test',now(),'qa-session',65,35)
			RETURNING id,created_at
		) SELECT id FROM added ORDER BY created_at DESC LIMIT 1`, u, k, a, g).Scan(&lastID))
		rows, err := (&usageLogRepository{sql: tx}).CacheDiagnosisRows(ctx, lastID)
		require.NoError(t, err)
		got := service.DiagnoseUsageCache(*rows)
		require.Equal(t, "compared", got.Status)
		require.InDelta(t, 50, *got.DropPP, 0.0001)
	})
	t.Run("Fable quota sample ordering and spend cutoff", func(t *testing.T) { testFableQuotaSamplePostgres(t, ctx, db) })
	t.Run("wide token totals across reporting queries", func(t *testing.T) {
		tx, err := db.BeginTx(ctx, nil)
		require.NoError(t, err)
		defer tx.Rollback()
		now := time.Now().UTC()
		from, to := now.Add(-time.Minute), now.Add(time.Minute)
		_, err = tx.ExecContext(ctx, `INSERT INTO usage_logs
			(user_id,api_key_id,account_id,group_id,model,created_at,input_tokens,output_tokens,cache_read_tokens)
			VALUES ($1,$2,$3,$4,'gemini-flash',$5,1500000000,750000000,17)`, u, k, a, g, now)
		require.NoError(t, err)
		repo := &usageLogRepository{sql: tx}
		stats, err := repo.GetUserStats(ctx, u, from, to)
		require.NoError(t, err)
		require.EqualValues(t, 2250000017, stats.TotalTokens)
		_, tpm, err := repo.getPerformanceStats(ctx, u)
		require.NoError(t, err)
		require.EqualValues(t, 450000000, tpm)
		trend, err := repo.GetAPIKeyUsageTrend(ctx, from, to, "day", 1)
		require.NoError(t, err)
		require.Len(t, trend, 1)
		require.EqualValues(t, 2250000017, trend[0].Tokens)
		byClass, err := repo.GetGeminiUsageTotalsBatch(ctx, []int64{a}, from, to)
		require.NoError(t, err)
		require.EqualValues(t, 2250000017, byClass[a].FlashTokens)
		require.Zero(t, byClass[a].ProTokens)
	})
	t.Run("user security history is tenant scoped, paginated and transaction consistent", func(t *testing.T) {
		user := seed(`INSERT INTO users(email,password_hash) VALUES ('security-qa@example.invalid','unused') RETURNING id`)
		s := service.NewUserService(NewUserRepository(nil, db), nil, nil, nil)
		exec := func(q string, args ...any) {
			t.Helper()
			_, err := db.ExecContext(ctx, q, args...)
			require.NoError(t, err)
		}
		page := func(id int64, kind, before string) *service.UserSecurityPage {
			t.Helper()
			r, err := s.SecurityHistory(ctx, id, kind, before)
			require.NoError(t, err)
			return r
		}
		exec(`INSERT INTO content_moderation_logs(user_id,flagged,action,mode,created_at,input_excerpt,matched_keyword)
			SELECT $1,true,CASE WHEN n=1 THEN 'cyber_policy' ELSE 'keyword_block' END,CASE WHEN n=1 THEN 'cyber_log_only' ELSE 'pre_block' END,
			'2026-05-19T15:00Z'::timestamptz,'input-private','rule-private' FROM generate_series(1,26)n`, user)
		exec(`INSERT INTO content_moderation_logs(user_id,flagged,action,auto_banned) VALUES($1,true,'cyber_policy',true),($2,false,'allow',false)`, u, user)
		first := page(user, "requests", "")
		require.Len(t, first.Items, 25)
		require.NotEmpty(t, first.NextCursor)
		for _, item := range first.Items {
			require.Equal(t, "request_blocked", item.Type)
			require.False(t, item.AccountDisabledAtEvent)
		}
		second := page(user, "requests", first.NextCursor)
		require.Len(t, second.Items, 1)
		require.Empty(t, second.NextCursor)
		require.Equal(t, "observed", second.Items[0].Type)
		require.Equal(t, "upstream_policy", second.Items[0].Reason)
		other := page(u, "requests", "")
		require.Len(t, other.Items, 1)
		require.True(t, other.Items[0].AccountDisabledAtEvent)
		raw, err := json.Marshal(first)
		require.NoError(t, err)
		require.NotContains(t, string(raw), "private")
		require.Empty(t, page(user, "account", "").Items)
		exec(`UPDATE users SET status='disabled' WHERE id=$1`, user)
		exec(`UPDATE users SET status='disabled' WHERE id=$1`, user)
		check := page(user, "account", "")
		require.Equal(t, "disabled", check.AccountStatus)
		require.Len(t, check.Items, 1)
		require.NotNil(t, check.Items[0].OccurredAt)
		require.Nil(t, check.Items[0].ReleasedAt)
		tx, err := db.BeginTx(ctx, nil)
		require.NoError(t, err)
		_, err = tx.ExecContext(ctx, `UPDATE users SET status='active' WHERE id=$1`, user)
		require.NoError(t, err)
		require.NoError(t, tx.Rollback())
		require.Nil(t, page(user, "account", "").Items[0].ReleasedAt)
		exec(`UPDATE users SET status='active' WHERE id=$1`, user)
		check = page(user, "account", "")
		require.Equal(t, "active", check.AccountStatus)
		require.Len(t, check.Items, 1)
		require.NotNil(t, check.Items[0].ReleasedAt)
		require.False(t, check.Items[0].ReleasedAt.Before(*check.Items[0].OccurredAt))
		exec(`UPDATE users SET status='disabled' WHERE id=$1`, user)
		exec(`DELETE FROM q_user_security_periods WHERE user_id=$1`, user) // fixture: disabled before this migration
		exec(`UPDATE users SET status='active' WHERE id=$1`, user)
		check = page(user, "account", "")
		require.Nil(t, check.Items[0].OccurredAt)
		require.NotNil(t, check.Items[0].ReleasedAt)
		require.Empty(t, page(u, "account", "").Items)
	})
	t.Run("newapi wallet history is bounded and identity scoped", func(t *testing.T) {
		const creds = `{"upstream_billing_kind":"newapi","api_key":"local","base_url":"https://relay.invalid/v1"}`
		id := seed(`INSERT INTO accounts(name,platform,type,credentials) VALUES ('history','openai','apikey',$1::jsonb) RETURNING id`, creds)
		client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
		repo := newAccountRepositoryWithSQL(client, db, nil)
		acct, err := repo.GetByID(ctx, id)
		require.NoError(t, err)
		binding := service.NewAPIBalanceBinding(acct)
		start := time.Now().UTC().Truncate(time.Second)
		_, err = db.ExecContext(ctx, `INSERT INTO q_newapi_balance_history(account_id,binding,observed_at,status,http_status)
			SELECT $1,$2,$3::timestamptz-n*interval '1 minute','failed',403 FROM generate_series(1,514)n`, id, binding, start)
		require.NoError(t, err)
		zero := int64(0)
		snap := &service.UpstreamBillingProbeSnapshot{NewAPIMode: true, Status: "ok", NewAPI: &service.NewAPIBalanceReading{WalletRemaining: &zero}, ReceivedAt: &start, LastAttemptAt: start}
		require.NoError(t, repo.UpdateUpstreamBillingProbeSnapshot(ctx, acct, snap, nil, service.BillingGroupInfo{}))
		acct, err = repo.GetByID(ctx, id)
		require.NoError(t, err)
		snap.Status = "failed"
		snap.LastError = "http_error"
		snap.HTTPStatus = 403
		snap.LastAttemptAt = start.Add(time.Minute)
		require.NoError(t, repo.UpdateUpstreamBillingProbeSnapshot(ctx, acct, snap, nil, service.BillingGroupInfo{}))
		var count int
		require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM q_newapi_balance_history WHERE account_id=$1`, id).Scan(&count))
		require.Equal(t, 512, count)
		rows, err := repo.ListNewAPIBalanceHistory(ctx, id, binding)
		require.NoError(t, err)
		require.Len(t, rows, 120)
		require.Nil(t, rows[0].Reading)
		require.Equal(t, 403, rows[0].HTTPStatus)
		require.True(t, rows[0].LastSuccessAt.Equal(start))
		require.NotNil(t, rows[1].Reading)
		require.EqualValues(t, 0, *rows[1].Reading.WalletRemaining)
		acct.Credentials["api_key"] = "rotated"
		require.ErrorIs(t, repo.UpdateUpstreamBillingProbeSnapshot(ctx, acct, snap, nil, service.BillingGroupInfo{}), service.ErrUpstreamBillingProbeIdentityChanged)
		rows, err = repo.ListNewAPIBalanceHistory(ctx, id, service.NewAPIBalanceBinding(acct))
		require.NoError(t, err)
		require.Empty(t, rows)
	})
	t.Run("deepseek tool prices survive group update and auth lookup", func(t *testing.T) {
		client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
		groups, keys := NewGroupRepository(client, db), NewAPIKeyRepository(client, db)
		gid := seed(`INSERT INTO groups(name, platform) VALUES ('media-price-qa','deepseek') RETURNING id`)
		seed(`INSERT INTO api_keys(user_id,group_id,key,name) VALUES ($1,$2,'media-qa-only','media') RETURNING id`, u, gid)
		full, err := groups.GetByIDLite(ctx, gid)
		require.NoError(t, err)
		require.Nil(t, full.OCRPricePer1kPages)
		for _, p := range []*float64{new(float64), func() *float64 { v := 1.25; return &v }(), nil} {
			full.OCRPricePer1kPages = p
			require.NoError(t, groups.Update(ctx, full))
			key, err := keys.GetByKeyForAuth(ctx, "media-qa-only")
			require.NoError(t, err)
			require.NotNil(t, key.Group)
			require.Equal(t, p, key.Group.OCRPricePer1kPages)
		}
	})
	sub := seed(`INSERT INTO user_subscriptions(user_id,group_id,starts_at,expires_at) VALUES ($1,$2,now(),now()+interval '1 hour') RETURNING id`, u, g)
	repo := NewUsageBillingRepository(nil, db)
	logs := newUsageLogRepositoryWithSQL(nil, db)
	t.Run("tool units survive all write paths and distinguish unknown from zero", func(t *testing.T) {
		for i, mode := range []string{"single", "batch", "best effort", "legacy"} {
			l := &service.UsageLog{RequestID: "tools-" + mode, UserID: u, APIKeyID: k, AccountID: a, Model: service.DeepSeekOCR.Label(), CreatedAt: time.Now()}
			upstream, delivered := 5, i
			if mode != "legacy" {
				l.MediaProviderUnits = &upstream
				l.MediaDeliveredUnits = &delivered
			}
			p := prepareUsageLogInsert(l)
			switch mode {
			case "batch":
				key := usageLogBatchKey(p.requestID, k)
				query, args := buildUsageLogBatchInsertQuery([]string{key}, map[string]usageLogInsertPrepared{key: p})
				_, err := db.ExecContext(ctx, query, args...)
				require.NoError(t, err)
			case "best effort":
				query, args := buildUsageLogBestEffortInsertQuery([]usageLogInsertPrepared{p})
				_, err := db.ExecContext(ctx, query, args...)
				require.NoError(t, err)
			default:
				_, err := logs.createSingle(ctx, db, l)
				require.NoError(t, err)
			}
			var id int64
			require.NoError(t, db.QueryRowContext(ctx, "SELECT id FROM usage_logs WHERE request_id=$1", l.RequestID).Scan(&id))
			got, err := logs.GetByID(ctx, id)
			require.NoError(t, err)
			require.Equal(t, l.MediaProviderUnits, got.MediaProviderUnits)
			require.Equal(t, l.MediaDeliveredUnits, got.MediaDeliveredUnits)
		}
	})
	now := time.Now().UTC()
	for _, mode := range []string{"balance", "subscription"} {
		cmd := service.UsageBillingCommand{RequestID: "partial-" + mode, APIKeyID: k, UserID: u, AccountID: a, OutputTokens: 40}
		kind := service.BillingTypeBalance
		if mode == "subscription" {
			cmd.SubscriptionID, cmd.SubscriptionCost = &sub, 0.03
			kind = service.BillingTypeSubscription
		} else {
			cmd.BalanceCost = 0.03
		}
		for _, want := range []bool{true, false} {
			result, err := repo.Apply(ctx, &cmd)
			require.NoError(t, err)
			require.Equal(t, want, result.Applied)
		}
		entry := &service.UsageLog{UserID: u, APIKeyID: k, AccountID: a, GroupID: &g, RequestID: cmd.RequestID,
			Model: "qa", OutputTokens: 40, ActualCost: .03, TotalCost: .4, BillingType: kind, CreatedAt: now}
		_, err := logs.createSingle(ctx, db, entry)
		require.NoError(t, err)
	}
	var balance, subscription float64
	require.NoError(t, db.QueryRowContext(ctx, `SELECT balance FROM users WHERE id=$1`, u).Scan(&balance))
	require.NoError(t, db.QueryRowContext(ctx, `SELECT daily_usage_usd FROM user_subscriptions WHERE id=$1`, sub).Scan(&subscription))
	require.InDelta(t, 9.97, balance, 1e-8)
	require.InDelta(t, .03, subscription, 1e-8)
	_, err = db.ExecContext(ctx, `UPDATE groups SET deleted_at=now() WHERE id=$1`, g)
	require.NoError(t, err)
	stats, err := logs.GetGroupStatsWithFilters(ctx, now.Add(-time.Minute), now.Add(time.Minute), 0, 0, 0, g, nil, nil, nil)
	require.NoError(t, err)
	require.Len(t, stats, 1)
	require.Equal(t, "qa-history", stats[0].GroupName)
	require.EqualValues(t, 2, stats[0].Requests)
	require.EqualValues(t, 80, stats[0].TotalTokens)
	require.InDelta(t, .8, stats[0].Cost, 1e-8)
	require.InDelta(t, .06, stats[0].ActualCost, 1e-8)
	t.Run("bounded dedup archive", func(t *testing.T) {
		testForkDedupArchive(t, ctx, db, u, k, a, sub)
	})
	t.Run("resume interrupted report index build", func(t *testing.T) {
		// Reproduce PostgreSQL's catalog state after a failed concurrent build,
		// without writing system catalogs. The other ready index must survive.
		var siblingBefore, siblingAfter int64
		sibling := `SELECT 'public.idx_usage_logs_api_key_created_stats'::regclass::oid::bigint`
		require.NoError(t, db.QueryRowContext(ctx, sibling).Scan(&siblingBefore))
		_, err := db.ExecContext(ctx, `DELETE FROM schema_migrations WHERE filename='254_q_key_user_report_indexes_notx.sql'`)
		require.NoError(t, err)
		_, err = db.ExecContext(ctx, `DROP INDEX CONCURRENTLY public.idx_usage_logs_user_created_dims`)
		require.NoError(t, err)
		_, err = db.ExecContext(ctx, `CREATE UNIQUE INDEX CONCURRENTLY idx_usage_logs_user_created_dims ON usage_logs(user_id)`)
		require.Error(t, err)
		var valid bool
		query := `SELECT indisvalid AND indisready FROM pg_index WHERE indexrelid='public.idx_usage_logs_user_created_dims'::regclass`
		require.NoError(t, db.QueryRowContext(ctx, query).Scan(&valid))
		require.False(t, valid)
		require.NoError(t, ApplyMigrations(ctx, db))
		require.NoError(t, db.QueryRowContext(ctx, query).Scan(&valid))
		require.True(t, valid)
		require.NoError(t, db.QueryRowContext(ctx, sibling).Scan(&siblingAfter))
		require.Equal(t, siblingBefore, siblingAfter)
	})
	t.Run("report covering index plans", func(t *testing.T) { testForkReportPlans(t, ctx, db) })
	t.Run("retry filtering precedes pagination and matches usage summaries", func(t *testing.T) {
		client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
		r := newUsageLogRepositoryWithSQL(client, db)
		from := time.Date(2026, 11, 16, 0, 0, 0, 0, time.UTC)
		to := from.Add(24 * time.Hour)
		_, err := db.ExecContext(ctx, `INSERT INTO usage_logs
			(user_id,api_key_id,account_id,group_id,model,created_at,request_id,retry_count)
			SELECT $1,$2,$3,$4,'retry-fixture',$5,'client:retry-' || n,n FROM generate_series(0,2) n`, u, k, a, g, from)
		require.NoError(t, err)
		for _, tc := range []struct {
			filter *bool
			count  int64
		}{{nil, 3}, {new(true), 2}, {new(false), 1}} {
			f := UsageLogFilters{Model: "retry-fixture", HasRetries: tc.filter, StartTime: &from, EndTime: &to}
			for i := 1; i <= int(tc.count); i++ {
				logs, p, err := r.ListWithFilters(ctx, pagination.PaginationParams{Page: i, PageSize: 1}, f)
				require.NoError(t, err)
				require.Len(t, logs, 1)
				if tc.filter != nil {
					require.Equal(t, tc.count, p.Total)
					require.Equal(t, *tc.filter, logs[0].RetryCount > 0)
				}
			}
			stats, err := r.GetStatsWithFilters(ctx, f)
			require.NoError(t, err)
			require.Equal(t, tc.count, stats.TotalRequests)
			trend, err := r.GetUsageTrendWithUsageFilters(ctx, from, to, "day", f)
			require.NoError(t, err)
			require.Len(t, trend, 1)
			require.Equal(t, tc.count, trend[0].Requests)
			models, err := r.GetModelStatsWithUsageFiltersBySource(ctx, from, to, f, "requested")
			require.NoError(t, err)
			require.Len(t, models, 1)
			require.Equal(t, tc.count, models[0].Requests)
			groups, err := r.GetGroupStatsWithUsageFilters(ctx, from, to, f)
			require.NoError(t, err)
			require.Len(t, groups, 1)
			require.Equal(t, tc.count, groups[0].Requests)
		}
	})
	t.Run("traffic replay and isolation", func(t *testing.T) { testForkTrafficPostgres(t, ctx, db) })
	t.Run("traffic retention and replay race", func(t *testing.T) { testTrafficRetentionPostgres(t, ctx, db) })
	t.Run("usage comparison and settled failure receipts", func(t *testing.T) { testUsageInspection(t, ctx, db, a) })
	t.Run("video retry settles the existing diagnostic row once", func(t *testing.T) {
		for _, mode := range []string{"single", "batch"} {
			t.Run(mode, func(t *testing.T) {
				before := func() float64 {
					var balance float64
					require.NoError(t, db.QueryRowContext(ctx, `SELECT balance FROM users WHERE id=$1`, u).Scan(&balance))
					return balance
				}
				initial := before()
				id := service.StableGrokVideoBillingRequestID("retry-" + mode)
				row := service.UsageLog{UserID: u, APIKeyID: k, AccountID: a, RequestID: id, VideoCount: 1,
					Model: "grok-imagine-video", RateMultiplier: 1, TotalCost: 0.8, CreatedAt: time.Now()}
				cmd := &service.UsageBillingCommand{RequestID: id, UserID: u, APIKeyID: k, AccountID: a, Model: row.Model, BalanceCost: .8, VideoUsage: &row}
				apply := func() (*service.UsageBillingApplyResult, error) {
					if mode == "single" {
						return repo.Apply(ctx, cmd)
					}
					results, err := repo.ApplyBatch(ctx, []*service.UsageBillingCommand{cmd})
					if err != nil {
						return nil, err
					}
					require.Len(t, results, 1)
					return results[0].Result, results[0].Err
				}
				// A failed log write must roll back the debit and its dedup key.
				_, err := apply()
				require.ErrorIs(t, err, service.ErrUsageBillingRequestConflict)
				require.Equal(t, initial, before())
				require.NoError(t, logs.CreateBestEffort(ctx, &row))
				var originalID int64
				var originalTime time.Time
				require.NoError(t, db.QueryRowContext(ctx, "SELECT id, created_at FROM usage_logs WHERE request_id=$1 AND api_key_id=$2", id, k).Scan(&originalID, &originalTime))
				row.ActualCost = .8
				row.CreatedAt = row.CreatedAt.Add(time.Minute)
				row.Model, row.RequestedModel = "grok-imagine-video-pro", "video-alias"
				row.UpstreamModel, row.UpstreamResponseModel = new("upstream-video"), new("resolved-video")
				row.UpstreamModelMismatch, row.ModelMappingChain = new(true), new("video-alias->upstream-video")
				cmd.Model, cmd.RequestFingerprint = row.Model, ""
				result, err := apply()
				require.NoError(t, err)
				require.True(t, result.Applied)
				require.Equal(t, originalID, result.VideoUsageID)
				again, err := apply()
				require.NoError(t, err)
				require.False(t, again.Applied)
				require.InDelta(t, initial-.8, before(), 1e-8)
				var count int
				var total float64
				require.NoError(t, db.QueryRowContext(ctx, "SELECT COUNT(*), SUM(actual_cost) FROM usage_logs WHERE request_id=$1 AND api_key_id=$2", id, k).Scan(&count, &total))
				require.Equal(t, 1, count)
				require.InDelta(t, .8, total, 1e-8)
				var correct bool
				require.NoError(t, db.QueryRowContext(ctx, `SELECT created_at=$2 AND model=$3 AND requested_model=$4
					AND upstream_model=$5 AND upstream_response_model=$6 AND upstream_model_mismatch
					AND model_mapping_chain=$7 FROM usage_logs WHERE id=$1`, originalID, originalTime, row.Model,
					row.RequestedModel, row.UpstreamModel, row.UpstreamResponseModel, row.ModelMappingChain).Scan(&correct))
				require.True(t, correct)

				// An existing paid row is never eligible for a second charge.
				row.RequestID = id + "-paid"
				_, err = logs.createSingle(ctx, db, &row)
				require.NoError(t, err)
				cmd.RequestID, cmd.RequestFingerprint = row.RequestID, ""
				_, err = apply()
				require.ErrorIs(t, err, service.ErrUsageBillingRequestConflict)
				require.InDelta(t, initial-.8, before(), 1e-8)
			})
		}
	})
	t.Run("confirmed refund rolls back and recovers exactly once", func(t *testing.T) {
		testConfirmedSubscriptionRefundPostgres(t, ctx, db)
	})
}

func testConfirmedSubscriptionRefundPostgres(t *testing.T, ctx context.Context, db *sql.DB) {
	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	groups := NewGroupRepository(client, db)
	subs := service.NewSubscriptionService(groups, NewUserSubscriptionRepository(client), nil, client, nil)
	defer subs.Stop()
	svc := service.NewPaymentService(client, nil, nil, nil, subs, nil, NewUserRepository(client, db), groups, nil)
	user, err := client.User.Create().SetEmail("refund@example.invalid").SetUsername("refund").SetPasswordHash("unused").Save(ctx)
	require.NoError(t, err)
	group, err := client.Group.Create().SetName("refund-qa").Save(ctx)
	require.NoError(t, err)
	now := time.Now().UTC().Truncate(time.Microsecond)
	sub, err := client.UserSubscription.Create().SetUserID(user.ID).SetGroupID(group.ID).
		SetStartsAt(now.AddDate(0, 0, -26)).SetExpiresAt(now.AddDate(0, 0, 4)).
		SetStatus(service.SubscriptionStatusActive).SetDailyUsageUsd(7).Save(ctx)
	require.NoError(t, err)
	provider, err := client.PaymentProviderInstance.Create().SetProviderKey(payment.TypeStripe).
		SetName("refund-qa").SetConfig("{}").SetSupportedTypes("stripe").SetEnabled(true).SetRefundEnabled(true).Save(ctx)
	require.NoError(t, err)
	// Empty trade number uses the local-only path. No gateway is contacted.
	order, err := client.PaymentOrder.Create().SetUserID(user.ID).SetUserEmail(user.Email).SetUserName(user.Username).
		SetAmount(100).SetPayAmount(100).SetFeeRate(0).SetRechargeCode("refund-qa").SetOutTradeNo("refund-qa").
		SetPaymentType(payment.TypeStripe).SetPaymentTradeNo("").SetOrderType(payment.OrderTypeSubscription).
		SetSubscriptionGroupID(group.ID).SetSubscriptionDays(30).SetStatus(service.OrderStatusCompleted).
		SetExpiresAt(now.Add(time.Hour)).SetPaidAt(now).SetClientIP("127.0.0.1").SetSrcHost("example.invalid").
		SetProviderInstanceID(strconv.FormatInt(provider.ID, 10)).Save(ctx)
	require.NoError(t, err)
	plan, early, err := svc.PrepareRefund(ctx, order.ID, 10, "partial", false, true)
	require.NoError(t, err)
	require.Nil(t, early)
	require.Equal(t, 3, plan.SubDaysToDeduct)
	_, err = db.ExecContext(ctx, `CREATE FUNCTION qa_fail_refund() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'qa refund audit offline'; END $$;
		CREATE TRIGGER qa_fail_refund BEFORE INSERT ON payment_audit_logs FOR EACH ROW
		WHEN (NEW.action LIKE 'REFUND_SUCCESS%') EXECUTE FUNCTION qa_fail_refund()`)
	require.NoError(t, err)
	_, err = svc.ExecuteRefund(ctx, plan)
	require.ErrorContains(t, err, "qa refund audit offline")
	check := func(status string, days int, successCount int) {
		t.Helper()
		current, err := client.UserSubscription.Get(ctx, sub.ID)
		require.NoError(t, err)
		require.True(t, current.ExpiresAt.Equal(sub.ExpiresAt.AddDate(0, 0, -days)))
		require.Equal(t, sub.DailyUsageUsd, current.DailyUsageUsd)
		reloaded, err := client.PaymentOrder.Get(ctx, order.ID)
		require.NoError(t, err)
		require.Equal(t, status, reloaded.Status)
		require.Equal(t, 10.0, reloaded.RefundAmount)
		var confirmed, settled int
		require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE action LIKE 'REFUND_CONFIRMED%'),
			count(*) FILTER (WHERE action LIKE 'REFUND_SUCCESS%') FROM payment_audit_logs WHERE order_id=$1`,
			strconv.FormatInt(order.ID, 10)).Scan(&confirmed, &settled))
		require.Equal(t, 1, confirmed)
		require.Equal(t, successCount, settled)
	}
	check(service.OrderStatusRefunding, 0, 0)
	_, err = db.ExecContext(ctx, `DROP TRIGGER qa_fail_refund ON payment_audit_logs; DROP FUNCTION qa_fail_refund()`)
	require.NoError(t, err)
	result, err := svc.QueryAndFinalizeRefund(ctx, order.ID)
	require.NoError(t, err)
	require.True(t, result.Success)
	_, err = svc.QueryAndFinalizeRefund(ctx, order.ID)
	require.Error(t, err)
	_, err = svc.ExecuteRefund(ctx, plan)
	require.Error(t, err)
	check(service.OrderStatusPartiallyRefunded, 3, 1)
}

func testForkDedupArchive(t *testing.T, ctx context.Context, db *sql.DB, user, key, account, sub int64) {
	cutoff := time.Now().Add(-time.Hour)
	_, err := db.ExecContext(ctx, `UPDATE usage_billing_dedup SET created_at = now()-interval '2 days'`)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO usage_billing_dedup(request_id,api_key_id,request_fingerprint)
		SELECT 'fresh-'||n,$1,'local' FROM generate_series(1,$2::int) n`, key, usageBillingDedupCleanupBatchSize*3)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO usage_billing_dedup(request_id,api_key_id,request_fingerprint,created_at)
		VALUES('late-old',$1,'local',now()-interval '2 days')`, key)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `ANALYZE usage_billing_dedup`)
	require.NoError(t, err)
	var plan string
	require.NoError(t, db.QueryRowContext(ctx, `EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) `+dedupCleanupPageSQL,
		0, int64(1)<<60, usageBillingDedupCleanupBatchSize).Scan(&plan))
	require.Contains(t, plan, `"Index Name": "usage_billing_dedup_pkey"`)
	require.Contains(t, plan, `"Actual Rows": 10000`)
	agg := newDashboardAggregationRepositoryWithSQL(db)
	count := func(query string) int {
		t.Helper()
		var n int
		require.NoError(t, db.QueryRowContext(ctx, query).Scan(&n))
		return n
	}
	require.NoError(t, agg.CleanupUsageBillingDedup(ctx, cutoff))
	require.Equal(t, 2, count(`SELECT count(*) FROM usage_billing_dedup_archive`))
	require.Equal(t, 1, count(`SELECT count(*) FROM usage_billing_dedup WHERE request_id='late-old'`), "one sparse page per tick")
	for range 4 {
		require.NoError(t, agg.CleanupUsageBillingDedup(ctx, cutoff))
	}
	require.Equal(t, 3, count(`SELECT count(*) FROM usage_billing_dedup_archive`))
	require.Equal(t, 30000, count(`SELECT count(*) FROM usage_billing_dedup`))
	repo := NewUsageBillingRepository(nil, db)
	for _, mode := range []string{"balance", "subscription"} {
		cmd := service.UsageBillingCommand{RequestID: "partial-" + mode, APIKeyID: key, UserID: user, AccountID: account, OutputTokens: 40}
		if mode == "subscription" {
			cmd.SubscriptionID, cmd.SubscriptionCost = &sub, .03
		} else {
			cmd.BalanceCost = .03
		}
		got, err := repo.Apply(ctx, &cmd)
		require.NoError(t, err)
		require.False(t, got.Applied)
	}
	require.Equal(t, 1, count(`SELECT count(*) FROM users WHERE balance=9.97`))
	require.Equal(t, 1, count(`SELECT count(*) FROM user_subscriptions WHERE daily_usage_usd=0.03`))
	_, err = db.ExecContext(ctx, `INSERT INTO usage_billing_dedup_archive(request_id,api_key_id,request_fingerprint,created_at)
		SELECT request_id,api_key_id,'different',created_at FROM usage_billing_dedup WHERE request_id='fresh-1'`)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `UPDATE usage_billing_dedup SET created_at=now()-interval '2 days' WHERE request_id='fresh-1'`)
	require.NoError(t, err)
	require.ErrorContains(t, agg.CleanupUsageBillingDedup(ctx, cutoff), "retained unmatched keys")
	require.Equal(t, 1, count(`SELECT count(*) FROM usage_billing_dedup WHERE request_id='fresh-1'`))
}
