//go:build unit

package repository

import (
	"context"
	"database/sql"
	"os"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestExtensionsPostgres(t *testing.T) {
	socket := os.Getenv("SUB2_GROUP_QA_SOCKET")
	if socket == "" {
		t.Skip("run ops/qa_group_usage.sh")
	}
	require.Regexp(t, `^/dev/shm/sub2-group\.[a-zA-Z0-9]{8}$`, socket)
	ctx := context.Background()
	db, err := sql.Open("postgres", "user=group_qa dbname=postgres sslmode=disable host="+socket)
	require.NoError(t, err)
	defer db.Close()
	db.SetMaxOpenConns(1)
	exec := func(q string) {
		t.Helper()
		_, e := db.Exec(q)
		require.NoError(t, e)
	}
	exec(`CREATE SCHEMA q_feature_tests; SET search_path=q_feature_tests;
	CREATE TABLE api_keys(id bigint PRIMARY KEY,deleted_at timestamptz);
	CREATE TABLE accounts(id bigint PRIMARY KEY,name text,deleted_at timestamptz);
	INSERT INTO api_keys VALUES(1,NULL);
	INSERT INTO accounts VALUES(2,'A',NULL),(3,'B',NULL);
	CREATE TABLE usage_logs(id bigint PRIMARY KEY,user_id bigint DEFAULT 9,api_key_id bigint DEFAULT 1,
	account_id bigint,created_at timestamptz DEFAULT now(),request_id text,model text DEFAULT 'm',
	requested_model text DEFAULT '',stream bool DEFAULT true,first_token_ms int,duration_ms int DEFAULT 2000,
	upstream_model text,upstream_response_model text,image_count int,image_output_tokens int,billing_mode text,request_type int,
	output_tokens int DEFAULT 11,input_tokens int DEFAULT 3,cache_read_tokens int DEFAULT 1,cache_creation_tokens int DEFAULT 0,
	retry_count int DEFAULT 1,retry_duration_ms int DEFAULT 42);
	INSERT INTO usage_logs(id,account_id,request_id,first_token_ms) VALUES (1,2,'client:aa',500),(2,2,'client:bb',1000),(3,2,'client:cc',3000);
	CREATE TABLE user_traffic_retention(singleton bool,retained_from timestamptz);
	INSERT INTO user_traffic_retention VALUES(true,now()-interval '2 hours');
	CREATE TABLE user_traffic_events(request_id text,user_id bigint,api_key_id bigint,started_at timestamptz,connection_metrics jsonb,outcome text DEFAULT 'completed');
	INSERT INTO user_traffic_events(request_id,user_id,api_key_id,started_at,connection_metrics) VALUES ('bb',9,1,now(),'{"body_read_ms":5,"user_wait_ms":10,"account_wait_ms":30,"headers_ms":55}'),
	('bb',8,3,now(),'{"body_read_ms":99}'),('aa',9,1,now(),'{"body_read_ms":77}'),('aa',9,1,now(),'{"body_read_ms":66}');
	CREATE TABLE ops_error_logs(created_at timestamptz DEFAULT now(),account_id bigint DEFAULT 3,model text DEFAULT 'm',
	requested_model text,user_id bigint,api_key_id bigint,client_request_id text,stream bool,
	is_count_tokens bool DEFAULT false,is_business_limited bool DEFAULT false,error_owner text,status_code int,upstream_status_code int);
	INSERT INTO ops_error_logs(error_owner,status_code,upstream_status_code) VALUES('provider',502,503),('platform',502,NULL),('client',400,NULL);
	INSERT INTO ops_error_logs(error_owner,status_code,is_business_limited) VALUES('platform',503,true);`)
	for _, name := range []string{"266_q_usage_export_jobs", "267_q_api_key_policy"} {
		q, e := os.ReadFile("../../migrations/" + name + ".sql")
		require.NoError(t, e)
		exec(string(q))
		exec(string(q))
	}
	keys := &apiKeyRepository{sql: db}
	policy, e := keys.GetKeyPolicy(ctx, 1)
	require.NoError(t, e)
	require.Empty(t, policy.AccountIDs)
	policy = service.KeyRoutePolicy{AccountIDs: []int64{2}, MaxInputTokens: 42}
	require.NoError(t, keys.PutKeyPolicy(ctx, 1, policy))
	require.Error(t, keys.PutKeyPolicy(ctx, 1, service.KeyRoutePolicy{AccountIDs: []int64{12}}))
	got, e := keys.GetKeyPolicy(ctx, 1)
	require.NoError(t, e)
	require.Equal(t, policy, got)
	since := time.Now().Add(-time.Hour)
	r := &usageLogRepository{sql: db, db: db}
	stats, e := r.Performance(ctx, since, 0, "m")
	require.NoError(t, e)
	require.Len(t, stats.Rows, 2)
	require.Equal(t, int64(2), stats.Rows[0].Samples)
	require.Equal(t, 750.0, *stats.Rows[0].P50)
	require.Equal(t, 25.0, *stats.Rows[0].Cache)
	require.Equal(t, int64(1), stats.Rows[1].UpstreamErrors)
	report, e := r.Performance(ctx, since, 2, "m")
	require.NoError(t, e)
	require.Len(t, report.Slow, 2)
	require.Equal(t, int64(5), *report.Slow[0].Body)
	require.Equal(t, int64(40), *report.Slow[0].Queue)
	require.Nil(t, report.Slow[1].Body)
	g, u, total, e := (&opsRepository{db: db}).FailureRates(ctx, &service.OpsDashboardFilter{StartTime: since, EndTime: time.Now().Add(time.Second)})
	require.NoError(t, e)
	require.Equal(t, []int64{1, 1, 6}, []int64{g, u, total})
	jobs := NewUsageExportRepository(db)
	j := &service.UsageExportJob{Scope: "admin", ActorUserID: 9, Format: "csv", Locale: "zh", Status: "pending"}
	require.NoError(t, jobs.CreateJobWithActiveCap(ctx, j, 1))
	job, e := jobs.ClaimNextPendingJob(ctx, "test")
	require.NoError(t, e)
	require.NotNil(t, job)
	done, e := jobs.CompleteJobWithFile(ctx, job.ID, 1, false, 1, time.Now().Add(time.Hour), false, 1, "", []byte("x"))
	require.NoError(t, e)
	require.True(t, done)
	_, e = jobs.GetJobFileForActor(ctx, job.ID, "admin", 12)
	require.Error(t, e)
	_, e = jobs.GetJobFileForActor(ctx, job.ID, "admin", 9)
	require.NoError(t, e)
	n, e := jobs.ExpireCompletedJobs(ctx, time.Now().Add(2*time.Hour))
	require.NoError(t, e)
	require.Equal(t, int64(1), n)
	var count int
	require.NoError(t, db.QueryRow("SELECT count(*) FROM usage_export_job_files").Scan(&count))
	require.Zero(t, count)
}
