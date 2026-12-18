//go:build unit

package repository

import (
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestAccountPerformancePostgres(t *testing.T) {
	ctx, conn := forkUsageTestConn(t)
	_, err := conn.ExecContext(ctx, `
	CREATE TEMP TABLE accounts(id bigint PRIMARY KEY,name text);
	INSERT INTO accounts VALUES(1,'A'),(2,'B');
	CREATE TEMP TABLE usage_logs(
	 id bigint PRIMARY KEY,account_id bigint DEFAULT 1,user_id bigint DEFAULT 10,api_key_id bigint DEFAULT 20,
	 request_id text,model text DEFAULT 'x',requested_model text DEFAULT ' m ',upstream_model text,upstream_response_model text,
	 stream bool DEFAULT true,first_token_ms int DEFAULT 500,duration_ms int DEFAULT 2000,output_tokens int DEFAULT 10,
	 input_tokens int DEFAULT 3,cache_read_tokens int DEFAULT 1,cache_creation_tokens int DEFAULT 0,
	 retry_count int DEFAULT 0,retry_duration_ms int DEFAULT 0,created_at timestamptz DEFAULT now(),
	 image_count int,image_output_tokens int,billing_mode text,request_type int);
	INSERT INTO usage_logs(id,request_id,retry_count) VALUES(1,'client:a',3),(2,'client:b',0),(3,'client:c',0),(4,'client:d',0);
	UPDATE usage_logs SET first_token_ms=1000 WHERE id=2;
	UPDATE usage_logs SET stream=false WHERE id=3;
	UPDATE usage_logs SET image_count=1 WHERE id=4;
	INSERT INTO usage_logs(id,request_id,requested_model) VALUES(5,'client:e','m-v2');
	INSERT INTO usage_logs(id,created_at) VALUES(6,now()-interval '25 hours'),(7,now()+interval '1 hour');
	INSERT INTO usage_logs(id,account_id,upstream_response_model) VALUES(8,2,'x'),(9,2,'y');
	CREATE TEMP TABLE user_traffic_retention(singleton bool,retained_from timestamptz);
	INSERT INTO user_traffic_retention VALUES(true,now()-interval '2 hours');
	CREATE TEMP TABLE user_traffic_events(request_id text,outcome text,user_id bigint DEFAULT 10,api_key_id bigint DEFAULT 20,
	 started_at timestamptz DEFAULT now(),connection_metrics jsonb);
	INSERT INTO user_traffic_events(request_id,outcome) VALUES
	 ('a','stream_error'),('b','completed'),('c','stream_error'),('d','stream_error'),('d','canceled'),
	 ('unbilled','stream_error'),('cancel','canceled'),('write','write_error'),('http','http_error'),('e','completed'),
	 ('ambiguous','stream_error');
	INSERT INTO user_traffic_events(request_id,outcome,user_id,api_key_id) VALUES ('b','stream_error',11,20),('a','completed',10,21);
	INSERT INTO user_traffic_events(request_id,outcome,started_at) VALUES ('b','stream_error',now()-interval '3 hours');
	CREATE TEMP TABLE ops_error_logs(created_at timestamptz DEFAULT now(),account_id bigint DEFAULT 1,model text DEFAULT 'fallback',
	 requested_model text DEFAULT 'm',user_id bigint DEFAULT 10,api_key_id bigint DEFAULT 20,stream bool DEFAULT true,client_request_id text,
	 is_count_tokens bool DEFAULT false,is_business_limited bool DEFAULT false,error_owner text DEFAULT 'provider',status_code int DEFAULT 502);
	INSERT INTO ops_error_logs(client_request_id) VALUES('a'),('unbilled'),('unbilled'),('cancel'),('write'),('http');
	INSERT INTO ops_error_logs(client_request_id,requested_model) VALUES('ambiguous','m'),('ambiguous','m-v2');
	INSERT INTO ops_error_logs(account_id) VALUES(3);
	`)
	require.NoError(t, err)
	s := service.NewUsageService(&usageLogRepository{sql: conn}, nil, nil, nil)
	since := time.Now().Add(-24 * time.Hour)
	report, err := s.Performance(ctx, since, 0, "m")
	require.NoError(t, err)
	require.Len(t, report.Rows, 3)
	r := report.Rows[0]
	require.Equal(t, "x", *r.EffectiveModel)
	require.Equal(t, int64(4), r.Requests)
	require.Equal(t, int64(2), r.Samples)
	require.Equal(t, 975.0, *r.P95)
	require.Equal(t, int64(3), r.TPSSamples)
	require.Equal(t, 5.0, *r.TPS)
	require.Equal(t, 25.0, *r.Cache)
	require.Equal(t, int64(1), r.Retries)
	require.Equal(t, 25.0, *r.RetryRate)
	require.Equal(t, int64(3), r.Streams)
	require.Equal(t, int64(2), r.Interruptions)
	require.InDelta(t, 200.0/3, *r.InterruptRate, 1e-6)
	require.Nil(t, report.Rows[1].EffectiveModel)
	require.Nil(t, report.Rows[1].InterruptRate)
	require.Equal(t, int64(1), report.Rows[2].UpstreamErrors)
	require.Nil(t, report.Rows[2].RetryRate)
	require.Nil(t, report.Rows[2].P95)
	slow, err := s.Performance(ctx, since, 1, "m")
	require.NoError(t, err)
	require.Len(t, slow.Slow, 2)
	require.Equal(t, int64(2), slow.Slow[0].ID)
}
