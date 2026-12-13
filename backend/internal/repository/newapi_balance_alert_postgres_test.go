//go:build unit

package repository

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func testNewAPIBalanceAlerts(t *testing.T, ctx context.Context, db *sql.DB) {
	r := &opsRepository{db: db}
	rule, err := r.CreateAlertRule(ctx, &service.OpsAlertRule{Name: "wallet-fixture", Enabled: true, Severity: "P1",
		MetricType: service.OpsNewAPIWalletUSD, Operator: "<", Threshold: 5, SustainedMinutes: 1, WindowMinutes: 1})
	require.NoError(t, err)
	now := rule.UpdatedAt.Add(time.Second)
	accts := newAccountRepositoryWithSQL(dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db))), db, nil)
	var ids [3]int64
	for i := range ids {
		err = db.QueryRowContext(ctx, `INSERT INTO accounts(name,platform,type,credentials,extra) VALUES
			($1::text,'openai','apikey',jsonb_build_object('api_key',$1::text,'base_url','https://relay.invalid','upstream_billing_kind','newapi'),
			'{"upstream_billing_probe_enabled":true}') RETURNING id`, fmt.Sprintf("wallet-key-%d", i)).Scan(&ids[i])
		require.NoError(t, err)
	}
	sample := func(i int, dollars int64, good bool) {
		t.Helper()
		a, err := accts.GetByID(ctx, ids[i])
		require.NoError(t, err)
		group := strings.Repeat("a", 64)
		if i == 2 {
			group = strings.Repeat("b", 64)
		}
		until, ratio := now.Add(30*time.Minute), 100.0
		raw := dollars * 100
		s := &service.UpstreamBillingProbeSnapshot{NewAPIMode: true, Status: "ok", HTTPStatus: 200, LastAttemptAt: now,
			ReceivedAt: &now, FreshUntil: &until, NewAPI: &service.NewAPIBalanceReading{WalletGroup: group, WalletRemaining: &raw,
				KeyUnlimited: new(bool), KeyRemaining: &raw, DisplayUnit: "USD", QuotaPerUnit: &ratio}}
		if !good {
			s.Status, s.HTTPStatus = "error", 403
		}
		require.NoError(t, accts.UpdateUpstreamBillingProbeSnapshot(ctx, a, s, nil, service.BillingGroupInfo{}))
	}
	sample(0, 1, true)
	sample(1, 1, true)
	sample(2, 2, true)
	check := func(created, resolved int) {
		t.Helper()
		e, n, err := r.EvaluateNewAPIBalanceRule(ctx, rule, now, "", nil, nil)
		require.NoError(t, err)
		require.Len(t, e, created)
		require.Equal(t, resolved, n)
	}
	check(0, 0)
	now = now.Add(time.Minute)
	type result struct {
		n   int
		err error
	}
	notifications := make(chan result, 8)
	for range cap(notifications) {
		go func() {
			e, _, err := r.EvaluateNewAPIBalanceRule(ctx, rule, now, "", nil, nil)
			notifications <- result{len(e), err}
		}()
	}
	total := 0
	for range cap(notifications) {
		got := <-notifications
		require.NoError(t, got.err)
		total += got.n
	}
	require.Equal(t, 2, total, "only one email candidate per wallet")
	check(0, 0)
	now = now.Add(time.Minute)
	sample(1, 100, false)
	check(0, 0)
	now = now.Add(time.Minute)
	sample(0, 100, true)
	check(0, 1)
	now = now.Add(time.Minute)
	sample(1, 0, true)
	check(0, 0)
	now = now.Add(time.Minute)
	check(1, 0)
	now = now.Add(time.Hour)
	check(0, 0)
	// A timestamp and balance left behind on a directly rotated credential
	// do not certify the replacement credential.
	_, err = db.ExecContext(ctx, `UPDATE accounts SET credentials=credentials||'{"api_key":"rotated-fixture"}' WHERE id=$1`, ids[0])
	require.NoError(t, err)
	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer tx.Rollback()
	points, err := newAPIBalancePoints(ctx, tx, service.OpsNewAPIKeyUSD, now, "", nil)
	require.NoError(t, err)
	require.Len(t, points, 2)
	for _, p := range points {
		require.NotEqual(t, ids[0], p.AccountID)
		require.Nil(t, p.USD)
	}
}
