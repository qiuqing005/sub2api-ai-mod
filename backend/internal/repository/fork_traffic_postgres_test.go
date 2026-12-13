//go:build unit

package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func testForkTrafficPostgres(t *testing.T, ctx context.Context, db *sql.DB) {
	r := newUsageLogRepositoryWithSQL(nil, db)
	start := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	ms := int64(20)
	e := service.TrafficEvent{EventID: uuid.NewString(), UserID: 101, APIKeyID: 201, RequestID: uuid.NewString(), Endpoint: "/v1/messages", Method: "POST", StartedAt: start, FinishedAt: start.Add(time.Second), UploadBytes: 123, DownloadBytes: 456, StatusCode: 200, Outcome: "stream_error", MeasurementVersion: 1, Connection: &service.TrafficConnectionMetrics{FirstVisibleMs: &ms}}
	o := e
	o.EventID, o.UserID, o.APIKeyID = uuid.NewString(), 102, 202
	o.RequestID = uuid.NewString()
	for range 2 {
		require.NoError(t, r.RecordTrafficBatch(ctx, []service.TrafficEvent{e, o}))
	}
	f, err := service.NewTrafficFilter("day", "2026-11-17", start)
	require.NoError(t, err)
	f.UserID = e.UserID
	rep, err := r.Traffic(ctx, f)
	require.NoError(t, err)
	require.Len(t, rep.Items, 1)
	require.EqualValues(t, 1, rep.Requests)
	require.EqualValues(t, 123, rep.UploadBytes)
	require.EqualValues(t, 456, rep.DownloadBytes)
	raw, err := json.Marshal(rep)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "first_visible_ms")
	require.NotContains(t, string(raw), o.RequestID)
	f.APIKeyID = o.APIKeyID
	rep, err = r.Traffic(ctx, f)
	require.NoError(t, err)
	require.Empty(t, rep.Items)
	require.Zero(t, rep.Requests)
	f.UserID, f.APIKeyID = 0, 0
	rep, err = r.Traffic(ctx, f)
	require.NoError(t, err)
	require.EqualValues(t, 2, rep.Requests)
	got, err := r.TrafficConnection(ctx, e.RequestID, "", 0)
	require.NoError(t, err)
	require.Equal(t, e.EventID, got.EventID)
	require.EqualValues(t, 20, *got.Connection.FirstVisibleMs)
	var opsID int64
	require.NoError(t, db.QueryRowContext(ctx, `INSERT INTO ops_error_logs
		(request_id,client_request_id,error_phase,error_type) VALUES ($1,$2,'upstream','fixture') RETURNING id`,
		o.RequestID, e.RequestID).Scan(&opsID))
	got, err = r.TrafficConnection(ctx, "", "", opsID)
	require.NoError(t, err)
	require.Equal(t, e.EventID, got.EventID, "upstream request ID must not select another connection")
	_, err = r.TrafficConnection(ctx, "missing", "", 0)
	require.ErrorIs(t, err, service.ErrTrafficConnectionMissing)
	o.EventID, o.RequestID = uuid.NewString(), e.RequestID
	require.NoError(t, r.RecordTraffic(ctx, o))
	_, err = r.TrafficConnection(ctx, e.RequestID, "", 0)
	require.ErrorIs(t, err, service.ErrTrafficConnectionAmbiguous)
	got, err = r.TrafficConnection(ctx, "", e.EventID, 0)
	require.NoError(t, err)
	require.Equal(t, e.UserID, got.UserID)

	t.Run("failed request retries count dispatches, not error entries", func(t *testing.T) {
		ops := NewOpsRepository(db)
		filter := &service.OpsErrorLogFilter{UserID: &e.UserID, View: "all"}
		one := func() *int {
			t.Helper()
			page, err := ops.ListErrorLogs(ctx, filter)
			require.NoError(t, err)
			require.Len(t, page.Errors, 1)
			return page.Errors[0].RetryCount
		}
		_, err := db.ExecContext(ctx, `UPDATE ops_error_logs SET user_id=$1,api_key_id=$2,status_code=499,
			upstream_errors='[{},{},{}]'::jsonb WHERE id=$3`, e.UserID, e.APIKeyID, opsID)
		require.NoError(t, err)
		_, err = db.ExecContext(ctx, `UPDATE user_traffic_events SET connection_metrics='{"attempts":4,"retry_duration_ms":530,"retry_attempts":[{"status":429,"elapsed_ms":30},{"status":429,"elapsed_ms":13},{"status":429,"elapsed_ms":17},{"status":0,"elapsed_ms":20}]}' WHERE event_id=$1`, e.EventID)
		require.NoError(t, err)
		require.Nil(t, one(), "disabled diagnostics")
		filter.IncludeRetryCount = true
		require.Equal(t, new(3), one())
		filter.HasRetries = new(true)
		page, err := ops.ListErrorLogs(ctx, filter)
		require.NoError(t, err)
		require.Equal(t, 1, page.Total)
		require.Len(t, page.Errors[0].RetryAttempts, 4)
		require.Equal(t, new(530), page.Errors[0].RetryDurationMs)
		logs := []service.UsageLog{{UserID: e.UserID, APIKeyID: e.APIKeyID, RequestID: "client:" + e.RequestID, RetryCount: 3}}
		require.NoError(t, r.hydrateBodyReadTimes(ctx, logs))
		require.Equal(t, page.Errors[0].RetryAttempts, logs[0].RetryAttempts)
		require.Nil(t, logs[0].BodyReadMs)
		filter.HasRetries = new(false)
		none := func() {
			t.Helper()
			page, err := ops.ListErrorLogs(ctx, filter)
			require.NoError(t, err)
			require.Zero(t, page.Total)
			require.Empty(t, page.Errors)
		}
		none()
		_, err = db.ExecContext(ctx, `UPDATE user_traffic_events SET connection_metrics='{"attempts":1}' WHERE event_id=$1`, e.EventID)
		require.NoError(t, err)
		require.Equal(t, new(0), one())
		_, err = db.ExecContext(ctx, `UPDATE ops_error_logs SET api_key_id=$1 WHERE id=$2`, o.APIKeyID, opsID)
		require.NoError(t, err)
		none()
		filter.HasRetries = nil
		require.Nil(t, one(), "same request ID must not match another user or key")
		duplicate := e
		duplicate.RequestID = uuid.NewString()
		_, err = db.ExecContext(ctx, `UPDATE ops_error_logs SET api_key_id=$1,client_request_id=$2 WHERE id=$3`, e.APIKeyID, duplicate.RequestID, opsID)
		require.NoError(t, err)
		for i := range 2 {
			duplicate.EventID = uuid.NewString()
			if i == 1 {
				duplicate.Connection = &service.TrafficConnectionMetrics{Attempts: new(int64(1))}
			}
			require.NoError(t, r.RecordTraffic(ctx, duplicate))
		}
		require.Nil(t, one(), "duplicate even when only one event has attempt data")
		filter.HasRetries = new(false)
		none()
		filter.HasRetries = new(true)
		none()
	})

	t.Run("body read times follow ownership and reject ambiguous events", func(t *testing.T) {
		logs := []service.UsageLog{
			{UserID: e.UserID, APIKeyID: e.APIKeyID, RequestID: "upstream-id"},
			{UserID: e.UserID, APIKeyID: e.APIKeyID, RequestID: "client:" + e.RequestID},
			{UserID: o.UserID, APIKeyID: e.APIKeyID, RequestID: "client:" + e.RequestID},
			{UserID: e.UserID, APIKeyID: o.APIKeyID, RequestID: "client:" + e.RequestID},
			{UserID: o.UserID, APIKeyID: o.APIKeyID, RequestID: "client:" + e.RequestID},
		}
		_, err := db.ExecContext(ctx, `UPDATE user_traffic_events SET connection_metrics=jsonb_build_object('body_read_ms',CASE WHEN user_id=$1 THEN 0 ELSE 12000 END) WHERE request_id=$2`, e.UserID, e.RequestID)
		require.NoError(t, err)
		require.NoError(t, r.hydrateBodyReadTimes(ctx, logs))
		require.Nil(t, logs[0].BodyReadMs)
		require.EqualValues(t, 0, *logs[1].BodyReadMs)
		require.Nil(t, logs[2].BodyReadMs)
		require.Nil(t, logs[3].BodyReadMs)
		require.EqualValues(t, 12000, *logs[4].BodyReadMs)
		e.EventID = uuid.NewString()
		require.NoError(t, r.RecordTraffic(ctx, e))
		logs[1].BodyReadMs = nil
		require.NoError(t, r.hydrateBodyReadTimes(ctx, logs))
		require.Nil(t, logs[1].BodyReadMs)
	})
}

func testTrafficRetentionPostgres(t *testing.T, ctx context.Context, db *sql.DB) {
	r := newUsageLogRepositoryWithSQL(nil, db)
	maintenance := newDashboardAggregationRepositoryWithSQL(db)
	cut := time.Date(2026, 11, 18, 18, 15, 0, 0, time.UTC)
	makeEvent := func(at time.Time, n int64) service.TrafficEvent {
		return service.TrafficEvent{EventID: uuid.NewString(), RequestID: uuid.NewString(), UserID: 817, APIKeyID: 818,
			StartedAt: at, FinishedAt: at.Add(time.Second), DownloadBytes: n, StatusCode: 200, MeasurementVersion: 1}
	}
	expired, edge, full := makeEvent(cut.Add(-time.Microsecond), 1000), makeEvent(cut, 15), makeEvent(cut.Add(time.Hour), 30)
	require.NoError(t, r.RecordTrafficBatch(ctx, []service.TrafficEvent{expired, edge, full}))
	// Force multiple delete transactions, without seeding any billing tables.
	_, err := db.ExecContext(ctx, `INSERT INTO user_traffic_events
	    (event_id,user_id,api_key_id,request_id,endpoint,method,started_at,finished_at,upload_bytes,download_bytes,status_code,outcome,request_complete,measurement_version)
	    SELECT gen_random_uuid(),817,818,'','/v1/messages','POST',$1,$1,0,0,200,'completed',true,1 FROM generate_series(1,4500)`, cut.Add(-48*time.Hour))
	require.NoError(t, err)
	require.NoError(t, maintenance.CleanupTraffic(ctx, cut))
	require.NoError(t, maintenance.CleanupTraffic(ctx, cut.Add(-72*time.Hour)))
	late := makeEvent(cut.Add(time.Minute), 5)
	require.NoError(t, r.RecordTrafficBatch(ctx, []service.TrafficEvent{expired, edge, full, late}))
	for _, view := range []string{"all", "summary", "details"} {
		f, err := service.NewTrafficFilter("day", "2026-11-18", cut)
		require.NoError(t, err)
		f.Start, f.End, f.Location, f.UserID, f.View = cut.Truncate(24*time.Hour), cut.Truncate(24*time.Hour).Add(24*time.Hour), time.UTC, 817, view
		report, err := r.Traffic(ctx, f)
		require.NoError(t, err)
		if view != "details" {
			require.EqualValues(t, 3, report.Requests)
			require.EqualValues(t, 50, report.DownloadBytes)
			require.True(t, report.RecordedSince.Equal(cut))
		}
		if view != "summary" {
			require.Len(t, report.Items, 3)
		}
	}
	_, err = r.TrafficConnection(ctx, "", expired.EventID, 0)
	require.ErrorIs(t, err, service.ErrTrafficConnectionMissing)
	var old int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM user_traffic_events WHERE started_at<$1`, cut).Scan(&old))
	require.Zero(t, old)
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM user_traffic_hourly WHERE bucket_start<$1`, cut).Scan(&old))
	require.Zero(t, old)
	// A replay already waiting on publication must observe the newly committed
	// bound, not the snapshot from before its blocked statement.
	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `UPDATE user_traffic_retention SET retained_from=$1 WHERE singleton`, cut.Add(2*time.Hour))
	require.NoError(t, err)
	waiting := makeEvent(cut.Add(5*time.Minute), 999)
	written := make(chan error, 1)
	go func() { written <- r.RecordTraffic(ctx, waiting) }()
	require.Eventually(t, func() bool {
		var n int
		return db.QueryRowContext(ctx, `SELECT count(*) FROM pg_stat_activity WHERE datname=current_database() AND wait_event_type='Lock' AND query LIKE 'WITH cutoff AS MATERIALIZED%'`).Scan(&n) == nil && n > 0
	}, 3*time.Second, 10*time.Millisecond)
	require.NoError(t, tx.Commit())
	require.NoError(t, <-written)
	require.NoError(t, db.QueryRowContext(ctx, `SELECT count(*) FROM user_traffic_events WHERE event_id=$1`, waiting.EventID).Scan(&old))
	require.Zero(t, old)
}
