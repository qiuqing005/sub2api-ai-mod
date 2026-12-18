//go:build unit

package repository

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func testUsageInspection(t *testing.T, ctx context.Context, db *sql.DB, account int64) {
	id := func(query string, args ...any) int64 {
		t.Helper()
		var result int64
		require.NoError(t, db.QueryRowContext(ctx, query, args...).Scan(&result))
		return result
	}
	grp := id(`INSERT INTO groups(name) VALUES ('inspection') RETURNING id`)
	userKey := func() (int64, int64) {
		user := id(`INSERT INTO users(email,password_hash,balance) VALUES ($1,'unused',10) RETURNING id`, uuid.NewString()+"@test.invalid")
		key := id(`INSERT INTO api_keys(user_id,group_id,key,name) VALUES ($1,$2,$3,'inspection') RETURNING id`, user, grp, uuid.NewString())
		return user, key
	}
	user, key := userKey()
	other, otherKey := userKey()
	sub := id(`INSERT INTO user_subscriptions(user_id,group_id,starts_at,expires_at) VALUES ($1,$2,now(),now()+interval '1 hour') RETURNING id`, user, grp)
	repo := &usageBillingRepository{db: db}
	ops := service.NewOpsService(NewOpsRepository(db), nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	errorRow := id(`INSERT INTO ops_error_logs(user_id,api_key_id,client_request_id,request_id,error_phase,error_type) VALUES($1,$2,'trace','upstream-same','upstream','fixture') RETURNING id`, user, key)
	detail := func() *service.FailedRequestSettlement {
		r, err := ops.GetUserErrorRequestDetail(ctx, user, errorRow)
		require.NoError(t, err)
		return r.Settlement
	}
	require.Nil(t, detail())
	zero := &service.UsageBillingCommand{UserID: user, APIKeyID: key, AccountID: account, RequestID: "upstream-turn", FailedDelivery: true, FailedCorrelationID: "client:trace"}
	for _, applied := range []bool{true, false} {
		res, err := repo.Apply(ctx, zero)
		require.NoError(t, err)
		require.Equal(t, applied, res.Applied)
		require.Equal(t, &service.FailedRequestSettlement{BalanceUSD: "0.00000000", SubscriptionUSD: "0.00000000"}, detail())
	}
	_, err := ops.GetUserErrorRequestDetail(ctx, other, errorRow)
	require.Error(t, err)
	different := *zero
	different.UserID, different.APIKeyID, different.BalanceCost = other, otherKey, .09
	different.RequestFingerprint = ""
	_, err = repo.Apply(ctx, &different)
	require.NoError(t, err)
	partial := &service.UsageBillingCommand{UserID: user, APIKeyID: key, AccountID: account, RequestID: "bill:part", FailedDelivery: true, FailedCorrelationID: "client:partial", BalanceCost: .125}
	plan := &service.UsageBillingCommand{UserID: user, APIKeyID: key, AccountID: account, RequestID: "bill:plan", DrainSettlement: true, FailedCorrelationID: "client:plan", SubscriptionID: &sub, SubscriptionCost: .25}
	for _, applied := range []bool{true, false} {
		res, err := repo.ApplyBatch(ctx, []*service.UsageBillingCommand{partial, plan})
		require.NoError(t, err)
		for _, r := range res {
			require.NoError(t, r.Err)
			require.Equal(t, applied, r.Result.Applied)
		}
	}
	reader := &opsRepository{db: db}
	for name, want := range map[string]service.FailedRequestSettlement{
		"partial": {BalanceUSD: "0.12500000", SubscriptionUSD: "0.00000000"},
		"plan":    {BalanceUSD: "0.00000000", SubscriptionUSD: "0.25000000"},
	} {
		r, err := reader.FailedRequestSettlement(ctx, user, key, "client:"+name)
		require.NoError(t, err)
		require.Equal(t, &want, r)
	}
	require.EqualValues(t, 1, id(`SELECT count(*) FROM users WHERE id=$1 AND balance=9.875`, user))
	require.EqualValues(t, 1, id(`SELECT count(*) FROM user_subscriptions WHERE id=$1 AND daily_usage_usd=.25`, sub))
	require.EqualValues(t, 1, id(`SELECT count(*) FROM users WHERE id=$1 AND balance=9.91`, other))
	bad := *plan
	invalid := int64(-1)
	bad.RequestID, bad.SubscriptionID, bad.FailedCorrelationID = "abort", &invalid, "client:abort"
	_, err = repo.Apply(ctx, &bad)
	require.Error(t, err)
	require.Zero(t, id(`SELECT count(*) FROM usage_billing_dedup WHERE request_id='abort'`))
	require.Zero(t, id(`SELECT count(*) FROM q_failed_request_settlements WHERE request_id='abort'`))

	logs := newUsageLogRepositoryWithSQL(nil, db)
	now := time.Now().UTC().Truncate(time.Microsecond)
	insert := func(at time.Time, group any, requested string, kind int, request string) int64 {
		return id(`INSERT INTO usage_logs(user_id,api_key_id,account_id,group_id,model,requested_model,request_type,stream,created_at,request_id,retry_count)
			VALUES($1,$2,$3,$4,'fixture-model',$5,$6,true,$7,$8,2) RETURNING id`, user, key, account, group, requested, kind, at, request)
	}
	query := func(anchor int64) []service.UsagePeer {
		rows, err := logs.RecentUsagePeers(ctx, anchor)
		require.NoError(t, err)
		return rows
	}
	insert(now.Add(-24*time.Hour-time.Microsecond), nil, "fixture-model", 2, uuid.NewString())
	edge := insert(now.Add(-24*time.Hour), nil, "", 0, uuid.NewString())
	insert(now.Add(-time.Second), grp, "fixture-model", 2, uuid.NewString())
	insert(now.Add(-time.Second), nil, "other", 2, uuid.NewString())
	insert(now.Add(-time.Second), nil, "fixture-model", 1, uuid.NewString())
	equal := insert(now, nil, "fixture-model", 2, uuid.NewString())
	anchor := insert(now, nil, "fixture-model", 2, "client:traffic-trace")
	insert(now, nil, "fixture-model", 2, uuid.NewString())
	rows := query(anchor)
	require.Len(t, rows, 2)
	require.Equal(t, equal, rows[0].ID)
	require.Equal(t, edge, rows[1].ID)
	require.Nil(t, rows[0].FirstTokenMs)
	require.Equal(t, 2, rows[0].RetryCount)
	require.Empty(t, query(insert(now, nil, "no-peers", 2, uuid.NewString())))
	for i := 0; i < 22; i++ {
		insert(now.Add(-time.Duration(i+1)*time.Minute), nil, "fixture-model", 2, uuid.NewString())
	}
	require.Len(t, query(anchor), 20)
	_, err = logs.RecentUsagePeers(ctx, -1)
	require.ErrorIs(t, err, sql.ErrNoRows)
	ms := int64(37)
	e := service.TrafficEvent{EventID: uuid.NewString(), UserID: user, APIKeyID: key, RequestID: "traffic-trace", Method: "POST", Endpoint: "/v1/messages", StartedAt: now, FinishedAt: now.Add(time.Second), StatusCode: 200, Outcome: "success", MeasurementVersion: 1, Connection: &service.TrafficConnectionMetrics{BodyReadMs: &ms}}
	require.NoError(t, logs.RecordTraffic(ctx, e))
	e.EventID, e.UserID, e.APIKeyID = uuid.NewString(), other, otherKey
	require.NoError(t, logs.RecordTraffic(ctx, e))
	observed, err := logs.UsageConnection(ctx, anchor)
	require.NoError(t, err)
	require.Equal(t, user, observed.UserID)
	require.Equal(t, &ms, observed.Connection.BodyReadMs)
	for _, tc := range []struct {
		request, status string
		cost            float64
	}{
		{"bill:plan", "full", .25},
		{"bill:part", "partial", .125},
		{"upstream-turn", "unbilled", 0},
	} {
		logID := insert(now, nil, "ledger", 2, tc.request)
		_, err = db.ExecContext(ctx, `UPDATE usage_logs SET actual_cost=$1 WHERE id=$2`, tc.cost, logID)
		require.NoError(t, err)
		for range 2 {
			receipt, err := logs.UsageInspectionSettlement(ctx, logID)
			require.NoError(t, err)
			require.NotNil(t, receipt)
			require.Equal(t, tc.status, receipt.Status)
		}
		if tc.request == "bill:part" {
			_, err = db.ExecContext(ctx, `UPDATE usage_logs SET actual_cost=.30 WHERE id=$1`, logID)
			require.NoError(t, err)
			receipt, err := logs.UsageInspectionSettlement(ctx, logID)
			require.NoError(t, err)
			require.Equal(t, "pending", receipt.Status)
		}
	}
	missing, err := logs.UsageInspectionSettlement(ctx, anchor)
	require.NoError(t, err)
	require.Nil(t, missing)
}
