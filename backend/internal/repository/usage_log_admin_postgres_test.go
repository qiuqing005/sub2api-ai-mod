//go:build unit

package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/Wei-Shaw/sub2api/internal/pkg/usagestats"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

// Run with sh ops/test-backlog-linux.sh postgres '^TestUsageAdminPostgres$'.
func TestUsageAdminPostgres(t *testing.T) {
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
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	var local bool
	require.NoError(t, db.QueryRowContext(ctx, `SELECT current_database()='fork_qa' AND current_user='release_qa' AND inet_server_addr() IS NULL`).Scan(&local))
	require.True(t, local)
	require.NoError(t, ApplyMigrations(ctx, db))
	db.SetMaxOpenConns(1)
	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	repo := newUsageLogRepositoryWithSQL(client, db)
	exec := func(q string, args ...any) {
		t.Helper()
		_, err := db.ExecContext(ctx, q, args...)
		require.NoError(t, err)
	}
	exec(`CREATE TEMP TABLE usage_logs (LIKE public.usage_logs INCLUDING ALL);
		CREATE TEMP TABLE user_traffic_events (LIKE public.user_traffic_events INCLUDING ALL);
		CREATE TEMP TABLE user_traffic_retention (LIKE public.user_traffic_retention INCLUDING ALL);
		CREATE TEMP TABLE q_group_usage_hours (LIKE public.q_group_usage_hours INCLUDING ALL);
		CREATE TEMP TABLE q_group_usage_hourly (LIKE public.q_group_usage_hourly INCLUDING ALL)`)
	from := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	to := from.Add(2 * time.Hour)
	exec(`INSERT INTO usage_logs(id,user_id,api_key_id,account_id,group_id,model,requested_model,created_at,
		request_id,retry_count,first_token_ms,duration_ms,output_tokens,billing_mode,request_type,inbound_endpoint)
		SELECT id,1,2,3,g,'raw','shown',$1::timestamptz + minutes * interval '1 minute',
			rid,retries,first_ms,duration,tokens,mode,kind,endpoint
		FROM (VALUES
			(101,4,0,  'client:a',3,NULL, 500, 10,'token',1,'/a'),
			(102,4,1,  'client:b',0,   0,1000, 90,'token',0,'/b'),
			(103,4,2,  'client:c',2,  31, 250, 10,'token',2,'/a'),
			(104,4,3,  'client:d',0,  10,1000,900,'image',1,'/a'),
			(105,4,60, 'client:e',1,  11,NULL, 10,'token',3,'/a'),
			(106,4,61, 'client:f',0,NULL,   0, 10,'token',1,'/b'),
			(107,4,62, 'g',       0,NULL,2000,900,'token',5,'/b'),
			(108,4,120,'client:h',9, 999,   1, 99,'token',1,'/b'),
			(109,5,0,  'client:i',9, 999,   1, 99,'token',1,'/b')
		) v(id,g,minutes,rid,retries,first_ms,duration,tokens,mode,kind,endpoint)`, from)
	exec(`INSERT INTO user_traffic_retention VALUES (true,$1)`, from)
	exec(`INSERT INTO user_traffic_events (event_id,user_id,api_key_id,request_id,endpoint,method,
		started_at,finished_at,upload_bytes,download_bytes,status_code,outcome,request_complete,connection_metrics)
		SELECT gen_random_uuid(),u,k,rid,'/a','POST',$1::timestamptz + age * interval '1 second',$1,
			0,0,200,'ok',true,jsonb_build_object('body_read_ms',ms)
		FROM (VALUES (1,2,'a',0,40),(1,2,'b',0,0),(9,2,'b',0,300),(1,9,'b',0,300),
			(1,2,'c',0,3),(1,2,'c',0,NULL),(1,2,'d',-1,1),(1,2,'e',0,5),
			(1,2,'f',0,-1),(1,2,'g',0,2)) v(u,k,rid,age,ms)`, from)

	base := UsageLogFilters{GroupID: 4, StartTime: &from, EndTime: &to, AdminDiagnostics: true}
	t.Run("cleanup deletes only listed models before the exclusive boundary", func(t *testing.T) {
		r := newUsageCleanupRepositoryWithSQL(nil, db)
		exec(`CREATE TEMP TABLE usage_cleanup_tasks (LIKE public.usage_cleanup_tasks INCLUDING ALL)`)
		exec(`INSERT INTO usage_cleanup_tasks(id,status,filters,created_by) VALUES(1,'running','{}',1)`)
		ok, err := r.CancelTask(ctx, 1, 1)
		require.NoError(t, err)
		require.True(t, ok)
		require.NoError(t, r.MarkTaskSucceeded(ctx, 1, 2))
		require.NoError(t, r.MarkTaskFailed(ctx, 1, 2, "late"))
		status, err := r.GetTaskStatus(ctx, 1)
		require.NoError(t, err)
		require.Equal(t, service.UsageCleanupStatusCanceled, status)
		start := from.AddDate(0, -1, 0)
		end := start.AddDate(0, 0, 1)
		name := "clean-A"
		exec(`INSERT INTO usage_logs(id,user_id,api_key_id,account_id,model,requested_model,created_at)
			VALUES (901,1,2,3,'clean-B','clean-A',$1), (902,1,2,3,'clean-A','clean-B',$1),
			       (903,1,2,3,'clean-A',NULL,$2::timestamptz - interval '1 microsecond'), (904,1,2,3,'clean-A','',$2)`, start, end)
		where, args := usageLogConditions(UsageLogFilters{StartTime: &start, EndTime: &end, Model: name, ModelFilterSource: usagestats.ModelSourceRequested})
		var ids string
		require.NoError(t, db.QueryRowContext(ctx, `SELECT string_agg(id::text,',' ORDER BY id) FROM usage_logs WHERE `+strings.Join(where, " AND "), args...).Scan(&ids))
		require.Equal(t, "901,903", ids)
		n, err := r.DeleteUsageLogsBatch(ctx, service.UsageCleanupFilters{StartTime: start, EndTime: end, Model: &name}, 10)
		require.NoError(t, err)
		require.EqualValues(t, 2, n)
		require.NoError(t, db.QueryRowContext(ctx, `SELECT string_agg(id::text,',' ORDER BY id) FROM usage_logs WHERE id BETWEEN 901 AND 904`).Scan(&ids))
		require.Equal(t, "902,904", ids)
		exec(`DELETE FROM pg_temp.usage_logs WHERE id BETWEEN 901 AND 904`)
	})
	t.Run("cache writes round trip and aggregate once", func(t *testing.T) {
		start := from.Add(-24 * time.Hour)
		end := start.Add(2 * time.Hour)
		group := int64(8)
		for _, row := range []*service.UsageLog{
			{RequestID: "write-1", CreatedAt: start, CacheCreationTokens: 18, CacheCreation5mTokens: 7, CacheCreation1hTokens: 11, CacheReadTokens: 30},
			{RequestID: "write-2", CreatedAt: start.Add(time.Hour), CacheCreationTokens: 13, CacheCreation30mTokens: 3, CacheCreation12hTokens: 10, CacheReadTokens: 5},
			{RequestID: "read-only", CreatedAt: start.Add(61 * time.Minute), CacheReadTokens: 19},
		} {
			row.UserID, row.APIKeyID, row.AccountID, row.GroupID, row.Model = 8, 2, 3, &group, "cache"
			inserted, err := repo.Create(ctx, row)
			require.NoError(t, err)
			require.True(t, inserted)
			got, err := repo.GetByID(ctx, row.ID)
			require.NoError(t, err)
			require.Equal(t, row.CacheCreationTokens, got.CacheCreationTokens)
			require.Equal(t, row.CacheCreation5mTokens, got.CacheCreation5mTokens)
			require.Equal(t, row.CacheCreation1hTokens, got.CacheCreation1hTokens)
			require.Equal(t, row.CacheCreation30mTokens, got.CacheCreation30mTokens)
			require.Equal(t, row.CacheCreation12hTokens, got.CacheCreation12hTokens)
			require.Equal(t, row.CacheReadTokens, got.CacheReadTokens)
		}
		require.NoError(t, newDashboardAggregationRepositoryWithSQL(db).refreshGroupHours(ctx, start, start.Add(time.Hour)))
		check := func(stats *UsageStats) {
			t.Helper()
			require.EqualValues(t, 31, stats.TotalCacheCreationTokens)
			require.EqualValues(t, 54, stats.TotalCacheReadTokens)
			require.EqualValues(t, 85, stats.TotalCacheTokens)
			require.EqualValues(t, 85, stats.TotalTokens)
		}
		for _, userID := range []int64{0, 8} {
			stats, err := repo.GetStatsWithFilters(ctx, UsageLogFilters{GroupID: group, UserID: userID, StartTime: &start, EndTime: &end, AdminDiagnostics: true})
			require.NoError(t, err)
			check(stats)
		}
		global, err := repo.GetGlobalStats(ctx, start, end)
		require.NoError(t, err)
		check(global)
	})

	t.Run("rollup plus raw tail and narrow filters", func(t *testing.T) {
		require.NoError(t, newDashboardAggregationRepositoryWithSQL(db).refreshGroupHours(ctx, from, from.Add(time.Hour)))
		check := func(f UsageLogFilters, requests, retries int64, p50 *float64) {
			t.Helper()
			stats, err := repo.GetStatsWithFilters(ctx, f)
			require.NoError(t, err)
			require.Equal(t, requests, stats.TotalRequests)
			require.Equal(t, retries, stats.AdminMetrics.TotalRetries)
			require.Equal(t, p50, stats.AdminMetrics.FirstTokenP50Ms)
		}
		check(base, 7, 6, new(10.5))
		f := base
		f.UserID, f.Model, f.ModelFilterSource = 1, "shown", usagestats.ModelSourceRequested
		f.HasRetries = new(true)
		check(f, 3, 6, new(21.0))
		f.HasRetries = new(false)
		check(f, 4, 0, new(5.0))
		f.RequestID = "client:b"
		check(f, 1, 0, new(0.0))
		f.RequestID = "client:a"
		check(f, 0, 0, nil)
		f.HasRetries = nil
		check(f, 1, 3, nil)
		f.AdminDiagnostics = false
		check(f, 1, 0, nil)
	})

	t.Run("full ordering before both pagination modes", func(t *testing.T) {
		bodyTimes := map[int64]*int64{101: new(int64(40)), 102: new(int64(0)), 105: new(int64(5))}
		for _, tc := range []struct {
			key       string
			asc, desc []int64
		}{
			{"first_token_ms", []int64{102, 104, 105, 103, 101, 106, 107}, []int64{103, 105, 104, 102, 107, 106, 101}},
			{"duration_ms", []int64{106, 103, 101, 102, 104, 107, 105}, []int64{107, 104, 102, 101, 103, 106, 105}},
			{"output_tps", []int64{101, 103, 102, 104, 105, 106, 107}, []int64{102, 103, 101, 107, 106, 105, 104}},
			{"body_read_ms", []int64{102, 105, 101, 103, 104, 106, 107}, []int64{101, 105, 102, 107, 106, 104, 103}},
		} {
			for dir, want := range map[string][]int64{"asc": tc.asc, "desc": tc.desc} {
				f := base
				f.ExactTotal = dir == "desc"
				var ids []int64
				for page := 1; page <= 4; page++ {
					p := pagination.PaginationParams{Page: page, PageSize: 2, SortBy: tc.key, SortOrder: dir}
					logs, result, err := repo.ListWithFilters(ctx, p, f)
					require.NoError(t, err)
					if f.ExactTotal {
						require.EqualValues(t, len(want), result.Total)
					} else {
						require.EqualValues(t, min(len(want), page*2+1), result.Total)
					}
					for _, row := range logs {
						ids = append(ids, row.ID)
						if tc.key == "body_read_ms" {
							require.Equal(t, bodyTimes[row.ID], row.BodyReadMs)
						}
					}
				}
				require.Equal(t, want, ids, "%s %s", tc.key, dir)
			}
		}
	})

	t.Run("hidden diagnostics and export keep the original order", func(t *testing.T) {
		for _, f := range []UsageLogFilters{
			{UserID: 1, GroupID: 4},
			{GroupID: 4, Export: true, AdminDiagnostics: true},
		} {
			p := pagination.PaginationParams{Page: 1, PageSize: 1, SortBy: "body_read_ms", SortOrder: "asc"}
			rows, _, err := repo.ListWithFilters(ctx, p, f)
			require.NoError(t, err)
			require.Len(t, rows, 1)
			require.EqualValues(t, 101, rows[0].ID)
		}
	})

	t.Run("plans over 10000 matches", func(t *testing.T) {
		exec(`INSERT INTO usage_logs(id,user_id,api_key_id,account_id,model,request_id,created_at,retry_count,
				first_token_ms,duration_ms,output_tokens)
			SELECT 1000+n,1,2,3,'plan','client:plan-'||n,$1,n%3,n%1000,1000+n,100
			FROM generate_series(1,10000) n`, from)
		exec(`INSERT INTO user_traffic_events(event_id,user_id,api_key_id,request_id,endpoint,method,
				started_at,finished_at,upload_bytes,download_bytes,status_code,outcome,request_complete,connection_metrics)
			SELECT gen_random_uuid(),1,2,'plan-'||n,'/a','POST',$1,$1,0,0,200,'ok',true,
				jsonb_build_object('body_read_ms',n%100) FROM generate_series(1,10000) n`, from)
		exec(`ANALYZE pg_temp.usage_logs; ANALYZE pg_temp.user_traffic_events`)
		explain := func(label, query string, args []any) {
			t.Helper()
			var data []byte
			require.NoError(t, db.QueryRowContext(ctx, `EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) `+query, args...).Scan(&data))
			var plan []struct {
				Plan reportPlanNode
				Ms   float64 `json:"Execution Time"`
			}
			require.NoError(t, json.Unmarshal(data, &plan))
			blocks := plan[0].Plan.Hit + plan[0].Plan.Read
			t.Logf("%s: %.2f ms, %d local blocks", label, plan[0].Ms, blocks)
			switch label {
			case "body_read_ms":
				require.Less(t, blocks, 10000, "avoid one traffic index probe per row on a broad selection")
			case "body_read_ms single":
				require.Contains(t, string(data), "user_traffic_events_request_id_idx")
			default:
				require.NotContains(t, string(data), "user_traffic_events")
			}
		}
		f := UsageLogFilters{Model: "plan"}
		q, args := repo.usageStatsQuery(f)
		explain("stats", q, args)
		f.AdminDiagnostics = true
		q, args = repo.usageStatsQuery(f)
		explain("admin stats", q, args)
		for _, key := range []string{"created_at", "first_token_ms", "duration_ms", "output_tps", "body_read_ms"} {
			q = usageLogPageQuery("WHERE model = $1", 2, pagination.PaginationParams{SortBy: key}, true)
			explain(key, q, []any{"plan", 21, 0})
		}
		q = usageLogPageQuery("WHERE request_id = $1", 2, pagination.PaginationParams{SortBy: "body_read_ms"}, true)
		explain("body_read_ms single", q, []any{"client:plan-1", 21, 0})
	})
}
