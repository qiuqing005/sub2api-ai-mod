//go:build unit

package service

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/ent/schema/mixins"
	"github.com/Wei-Shaw/sub2api/internal/payment"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/stretchr/testify/require"
)

type recoveryRefundProvider struct {
	refundProviderTestDouble
	status, queryStatus string
	onRefund, onQuery   func()
	requests, queries   int
	submitErr           error
	lastRequest         payment.RefundRequest
	lastQuery           payment.RefundQueryRequest
}

func (r *recoveryRefundProvider) Refund(_ context.Context, req payment.RefundRequest) (*payment.RefundResponse, error) {
	r.requests++
	r.lastRequest = req
	if r.onRefund != nil {
		r.onRefund()
	}
	if r.submitErr != nil {
		return nil, r.submitErr
	}
	if r.status == "" {
		return nil, context.DeadlineExceeded
	}
	return &payment.RefundResponse{Status: r.status, RefundID: "rf_recovery"}, nil
}

func (r *recoveryRefundProvider) QueryRefund(_ context.Context, req payment.RefundQueryRequest) (*payment.RefundResponse, error) {
	r.queries++
	r.lastQuery = req
	if r.onQuery != nil {
		r.onQuery()
	}
	return &payment.RefundResponse{Status: r.queryStatus, RefundID: "rf_recovery"}, nil
}

// Exercise real subscription writes with the order transaction. SQLite has
// no FOR UPDATE, so the test adapter only substitutes the locking read.
type refundSubscriptionRepo struct {
	userSubRepoNoop
	client *dbent.Client
	id     int64
}

func (r *refundSubscriptionRepo) GetActiveByUserIDAndGroupID(ctx context.Context, uid, gid int64) (*UserSubscription, error) {
	sub, err := r.client.UserSubscription.Get(ctx, r.id)
	if err != nil || sub.UserID != uid || sub.GroupID != gid || sub.Status != SubscriptionStatusActive {
		return nil, ErrSubscriptionNotFound
	}
	return &UserSubscription{ID: sub.ID, UserID: uid, GroupID: gid, Status: sub.Status, ExpiresAt: sub.ExpiresAt}, nil
}

func (r *refundSubscriptionRepo) GetByIDForUpdate(ctx context.Context, id int64) (*UserSubscription, error) {
	sub, err := dbent.TxFromContext(ctx).UserSubscription.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	return &UserSubscription{ID: sub.ID, UserID: sub.UserID, GroupID: sub.GroupID, Status: sub.Status, StartsAt: sub.StartsAt, ExpiresAt: sub.ExpiresAt}, nil
}

func (r *refundSubscriptionRepo) ExtendExpiry(ctx context.Context, id int64, expires time.Time) error {
	return dbent.TxFromContext(ctx).UserSubscription.UpdateOneID(id).SetExpiresAt(expires).Exec(ctx)
}

func (r *refundSubscriptionRepo) UpdateStatus(ctx context.Context, id int64, status string) error {
	return dbent.TxFromContext(ctx).UserSubscription.UpdateOneID(id).SetStatus(status).Exec(ctx)
}

func newRefundSubscriptionFixture(t *testing.T, prov *recoveryRefundProvider) (*PaymentService, *dbent.PaymentOrder, *dbent.UserSubscription) {
	t.Helper()
	ctx := context.Background()
	client := newPaymentConfigServiceTestClient(t)
	o := createCompletedRefundableOrderForTest(t, ctx, client, "subscription")
	group, err := client.Group.Create().SetName("refund-test").Save(ctx)
	require.NoError(t, err)
	o, err = client.PaymentOrder.UpdateOneID(o.ID).SetOrderType(payment.OrderTypeSubscription).
		SetSubscriptionDays(30).SetSubscriptionGroupID(group.ID).SetPayAmount(60).Save(ctx)
	require.NoError(t, err)
	now := time.Now().UTC().Truncate(time.Microsecond)
	sub, err := client.UserSubscription.Create().SetUserID(o.UserID).SetGroupID(group.ID).
		SetStartsAt(now.AddDate(0, 0, -26)).SetExpiresAt(now.AddDate(0, 0, 4)).
		SetStatus(SubscriptionStatusActive).SetDailyUsageUsd(7).Save(ctx)
	require.NoError(t, err)
	ss := NewSubscriptionService(nil, &refundSubscriptionRepo{client: client, id: sub.ID}, nil, client, nil)
	t.Cleanup(ss.Stop)
	t.Cleanup(replacePaymentProviderFactoryForTest(t, prov))
	return &PaymentService{entClient: client, subscriptionSvc: ss, loadBalancer: &captureLoadBalancer{}}, o, sub
}

func prepareRecoveryRefund(t *testing.T, s *PaymentService, o *dbent.PaymentOrder, amount float64) *RefundPlan {
	t.Helper()
	p, early, err := s.PrepareRefund(context.Background(), o.ID, amount, "recovery", false, true)
	require.NoError(t, err)
	require.Nil(t, early)
	return p
}

func TestRefundSubscriptionRealTerm(t *testing.T) {
	for _, tc := range []struct {
		name, status, query, want string
		amount                    float64
		shorten                   time.Duration
	}{
		{"partial", "success", "", OrderStatusPartiallyRefunded, 10, 72 * time.Hour},
		{"fractional", "pending", "success", OrderStatusPartiallyRefunded, 1, 432 * time.Minute},
		{"sync rejected", "failed", "", OrderStatusCompleted, 100, 0},
		{"async rejected", "pending", "failed", OrderStatusRefundFailed, 100, 0},
		{"async partial rejected", "pending", "failed", OrderStatusRefundFailed, 10, 0},
		{"exhaust remaining", "pending", "success", OrderStatusRefunded, 100, 96 * time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			prov := &recoveryRefundProvider{status: tc.status, queryStatus: tc.query}
			s, o, sub := newRefundSubscriptionFixture(t, prov)
			plan := prepareRecoveryRefund(t, s, o, tc.amount)
			if tc.amount == 10 {
				require.Equal(t, 3, plan.SubDaysToDeduct)
			}
			start := time.Now()
			result, err := s.ExecuteRefund(ctx, plan)
			require.NoError(t, err)
			if tc.query != "" {
				held, err := s.entClient.UserSubscription.Get(ctx, sub.ID)
				require.NoError(t, err)
				require.True(t, held.ExpiresAt.Equal(sub.ExpiresAt))
				d, err := s.latestRefundPendingDetail(ctx, o.ID)
				require.NoError(t, err)
				require.NotNil(t, d.Subscription)
				require.True(t, d.Subscription.ExpiresAt.Equal(sub.ExpiresAt))
				require.Equal(t, sub.Status, d.Subscription.Status)
				result, err = s.QueryAndFinalizeRefund(ctx, o.ID)
				require.NoError(t, err)
				require.Equal(t, formatGatewayRefundAmount(tc.amount*0.6, o), prov.lastQuery.Amount)
			}
			require.Equal(t, tc.shorten > 0, result.Success)
			reloaded, err := s.entClient.PaymentOrder.Get(ctx, o.ID)
			require.NoError(t, err)
			require.Equal(t, tc.want, reloaded.Status)
			_, err = s.QueryAndFinalizeRefund(ctx, o.ID)
			require.Equal(t, "INVALID_STATUS", infraerrors.Reason(err))
			current, err := s.entClient.UserSubscription.Get(ctx, sub.ID)
			require.NoError(t, err)
			require.Nil(t, current.DeletedAt)
			require.Equal(t, sub.DailyUsageUsd, current.DailyUsageUsd)
			if tc.want == OrderStatusRefunded {
				require.Equal(t, SubscriptionStatusExpired, current.Status)
				require.WithinRange(t, current.ExpiresAt, start.Truncate(time.Microsecond), time.Now())
			} else {
				require.Equal(t, sub.Status, current.Status)
				require.True(t, current.ExpiresAt.Equal(sub.ExpiresAt.Add(-tc.shorten)))
			}
			require.Equal(t, 1, prov.requests)
		})
	}
}

func TestRefundConfirmedSurvivesDisconnectAndLocalWriteFailure(t *testing.T) {
	for _, query := range []bool{false, true} {
		name := "sync"
		if query {
			name = "query"
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			call, cancel := context.WithCancel(ctx)
			defer cancel()
			prov := &recoveryRefundProvider{status: "success", onRefund: cancel}
			if query {
				prov = &recoveryRefundProvider{status: "pending", queryStatus: "success", onQuery: cancel}
			}
			s, o, sub := newRefundSubscriptionFixture(t, prov)
			_, err := s.entClient.ExecContext(ctx, `CREATE TRIGGER fail_local_refund BEFORE INSERT ON payment_audit_logs
				WHEN NEW.action = 'REFUND_SUCCESS' BEGIN SELECT RAISE(ABORT, 'injected local failure'); END`)
			require.NoError(t, err)
			_, err = s.ExecuteRefund(call, prepareRecoveryRefund(t, s, o, 10))
			if query {
				require.NoError(t, err)
				_, err = s.QueryAndFinalizeRefund(call, o.ID)
			}
			require.ErrorContains(t, err, "injected local failure")
			require.ErrorIs(t, call.Err(), context.Canceled)
			require.Equal(t, 1, countRefundAuditsForTest(t, ctx, s.entClient, o.ID, "REFUND_CONFIRMED"))
			current, err := s.entClient.UserSubscription.Get(ctx, sub.ID)
			require.NoError(t, err)
			require.True(t, sub.ExpiresAt.Equal(current.ExpiresAt))
			_, _, err = s.PrepareRefund(ctx, o.ID, 0, "retry", true, true)
			require.Equal(t, "INVALID_STATUS", infraerrors.Reason(err))
			_, err = s.entClient.ExecContext(ctx, `DROP TRIGGER fail_local_refund`)
			require.NoError(t, err)

			// A new service without a provider can finish from the durable receipt.
			restarted := &PaymentService{entClient: s.entClient, subscriptionSvc: s.subscriptionSvc}
			result, err := restarted.QueryAndFinalizeRefund(ctx, o.ID)
			require.NoError(t, err)
			require.True(t, result.Success)
			require.Equal(t, 3, result.SubDaysDeducted)
			current, err = s.entClient.UserSubscription.Get(ctx, sub.ID)
			require.NoError(t, err)
			require.True(t, sub.ExpiresAt.Add(-72*time.Hour).Equal(current.ExpiresAt))
			require.Equal(t, 1, prov.requests)
			require.Equal(t, 1, countRefundAuditsForTest(t, ctx, s.entClient, o.ID, "REFUND_SUCCESS"))
		})
	}
}

func TestRefundConfirmedAfterDisconnect(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	client := newPaymentConfigServiceTestClient(t)
	o := createCompletedRefundableOrderForTest(t, ctx, client, "disconnect")
	w := &refundHoldWallet{balance: 100}
	prov := &recoveryRefundProvider{status: "success", onRefund: cancel}
	t.Cleanup(replacePaymentProviderFactoryForTest(t, prov))
	s := &PaymentService{entClient: client, userRepo: w.repo(o.UserID), loadBalancer: &captureLoadBalancer{}}
	res, err := s.ExecuteRefund(ctx, prepareRecoveryRefund(t, s, o, 100))
	require.NoError(t, err)
	require.True(t, res.Success)
	require.ErrorIs(t, ctx.Err(), context.Canceled)
	saved, err := client.PaymentOrder.Get(context.Background(), o.ID)
	require.NoError(t, err)
	require.Equal(t, OrderStatusRefunded, saved.Status)
	require.Zero(t, w.balance)
	require.Equal(t, 1, prov.requests)
}

func TestRefundLostResponseQueryOnly(t *testing.T) {
	ctx := context.Background()
	client := newPaymentConfigServiceTestClient(t)
	o := createCompletedRefundableOrderForTest(t, ctx, client, "lost-response")
	w := &refundHoldWallet{balance: 100}
	prov := &recoveryRefundProvider{queryStatus: "unknown"}
	t.Cleanup(replacePaymentProviderFactoryForTest(t, prov))
	s := &PaymentService{entClient: client, userRepo: w.repo(o.UserID), loadBalancer: &captureLoadBalancer{}}
	res, err := s.ExecuteRefund(ctx, prepareRecoveryRefund(t, s, o, 40))
	require.NoError(t, err)
	require.False(t, res.Success)
	_, err = s.QueryAndFinalizeRefund(ctx, o.ID)
	require.Error(t, err)
	_, _, err = s.PrepareRefund(ctx, o.ID, 0, "retry", true, true)
	require.Equal(t, "INVALID_STATUS", infraerrors.Reason(err))
	require.Equal(t, 60.0, w.balance)
	prov.queryStatus = "failed"
	res, err = s.QueryAndFinalizeRefund(ctx, o.ID)
	require.NoError(t, err)
	require.False(t, res.Success)
	require.Equal(t, 1, prov.requests)
	require.Equal(t, 2, prov.queries)
	require.Equal(t, 100.0, w.balance)
	require.Equal(t, 1, w.deductCalls)
	require.Equal(t, 1, w.restoreCalls)
}

func TestRefundFailedHoldRecoveredOnceAcrossAttempts(t *testing.T) {
	ctx := context.Background()
	client := newPaymentConfigServiceTestClient(t)
	_, err := client.ExecContext(ctx, `CREATE UNIQUE INDEX refund_audit_uniq ON payment_audit_logs(order_id,action)`)
	require.NoError(t, err)
	o := createCompletedRefundableOrderForTest(t, ctx, client, "hold-retry")
	w := &refundHoldWallet{balance: 100}
	repo := w.repo(o.UserID)
	restore := repo.updateBalanceFn
	repo.updateBalanceFn = func(context.Context, int64, float64) error { return errors.New("unavailable") }
	prov := &recoveryRefundProvider{status: "pending", queryStatus: "failed"}
	t.Cleanup(replacePaymentProviderFactoryForTest(t, prov))
	s := &PaymentService{entClient: client, userRepo: repo, loadBalancer: &captureLoadBalancer{}}
	for i := 0; i < 2; i++ {
		_, err := s.ExecuteRefund(ctx, prepareRecoveryRefund(t, s, o, 40))
		require.NoError(t, err)
		res, err := s.QueryAndFinalizeRefund(ctx, o.ID)
		require.NoError(t, err)
		require.Contains(t, res.Warning, "rollback failed")
		require.Equal(t, 60.0, w.balance)
		require.Equal(t, 1, w.deductCalls)
	}
	_, _, err = s.PrepareRefund(ctx, o.ID, 50, "changed", true, true)
	require.Equal(t, "REFUND_HOLD_EXISTS", infraerrors.Reason(err))
	stale := prepareRecoveryRefund(t, s, o, 40)
	repo.updateBalanceFn = restore
	_, err = s.QueryAndFinalizeRefund(ctx, o.ID)
	require.NoError(t, err)
	_, err = s.QueryAndFinalizeRefund(ctx, o.ID)
	require.Equal(t, "INVALID_STATUS", infraerrors.Reason(err))
	_, err = s.ExecuteRefund(ctx, stale)
	require.Equal(t, "CONFLICT", infraerrors.Reason(err))
	require.Equal(t, 2, prov.requests)
	require.Equal(t, 2, prov.queries)
	require.Equal(t, 100.0, w.balance)
	require.Equal(t, 1, w.restoreCalls)
	prov.status = "success"
	_, err = s.ExecuteRefund(ctx, prepareRecoveryRefund(t, s, o, 40))
	require.NoError(t, err)
	require.Equal(t, 2, w.deductCalls)
	require.Equal(t, 60.0, w.balance)
}

func TestRefundLegacyRevokedSubscriptionRestoresOriginalExpiryOnly(t *testing.T) {
	for _, tc := range []struct {
		name    string
		deleted time.Duration
		restore bool
	}{
		{"old refund revoked four remaining days", -time.Second, true},
		{"later manual revoke", time.Minute, false},
		{"unrelated earlier revoke", -time.Hour, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			prov := &recoveryRefundProvider{queryStatus: "failed"}
			s, o, sub := newRefundSubscriptionFixture(t, prov)
			client := s.entClient
			require.NoError(t, client.PaymentOrder.UpdateOneID(o.ID).SetStatus(OrderStatusRefundPending).SetRefundAmount(100).Exec(ctx))
			require.NoError(t, client.UserSubscription.UpdateOneID(sub.ID).SetDeletedAt(time.Now().Add(tc.deleted)).Exec(ctx))
			require.NoError(t, createPaymentAuditLogTx(ctx, client, o.ID, "REFUND_PENDING", map[string]any{
				"deductionHeld": true, "deductionType": payment.DeductionTypeSubscription, "subscriptionID": sub.ID,
				"subDaysDeducted": 30, "refundID": "rf_recovery",
			}))
			res, err := s.QueryAndFinalizeRefund(ctx, o.ID)
			require.NoError(t, err)
			require.False(t, res.Success)
			if tc.restore {
				require.NotContains(t, res.Warning, "rollback failed")
			} else {
				require.Contains(t, res.Warning, "rollback failed")
			}
			_, err = s.QueryAndFinalizeRefund(ctx, o.ID)
			require.Error(t, err)
			require.Equal(t, 1, prov.queries)
			saved, err := client.UserSubscription.Get(mixins.SkipSoftDelete(ctx), sub.ID)
			require.NoError(t, err)
			require.Equal(t, tc.restore, saved.DeletedAt == nil)
			require.True(t, saved.ExpiresAt.Equal(sub.ExpiresAt), "must not credit 30 days")
			require.Equal(t, sub.DailyUsageUsd, saved.DailyUsageUsd)
		})
	}
}

func TestRefundReconcileLegacyRefundingNeverReissuesOrGuessesDebit(t *testing.T) {
	for _, tc := range []struct {
		name   string
		amount float64
		status string
		want   string
	}{
		{"known amount", 40, "success", OrderStatusPartiallyRefunded},
		{"no amount", 0, "success", OrderStatusRefunding},
		{"unknown hold", 40, "failed", OrderStatusRefunding},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			client := newPaymentConfigServiceTestClient(t)
			o := createCompletedRefundableOrderForTest(t, ctx, client, "legacy")
			require.NoError(t, client.PaymentOrder.UpdateOneID(o.ID).SetStatus(OrderStatusRefunding).
				SetRefundAmount(tc.amount).SetPayAmount(50).Exec(ctx))
			w := &refundHoldWallet{balance: 60}
			prov := &recoveryRefundProvider{queryStatus: tc.status}
			t.Cleanup(replacePaymentProviderFactoryForTest(t, prov))
			s := &PaymentService{entClient: client, userRepo: w.repo(o.UserID), loadBalancer: &captureLoadBalancer{}}
			res, err := s.QueryAndFinalizeRefund(ctx, o.ID)
			if tc.want == OrderStatusRefunding {
				require.Equal(t, "REFUND_RECONCILIATION_REQUIRED", infraerrors.Reason(err))
			} else {
				require.NoError(t, err)
				require.True(t, res.Success)
				require.Equal(t, "20.00", prov.lastQuery.Amount)
			}
			stored, err := client.PaymentOrder.Get(ctx, o.ID)
			require.NoError(t, err)
			require.Equal(t, tc.want, stored.Status)
			_, _, err = s.PrepareRefund(ctx, o.ID, 100, "retry", true, true)
			require.Equal(t, "INVALID_STATUS", infraerrors.Reason(err))
			require.Zero(t, prov.requests)
			require.Equal(t, 1, prov.queries)
			require.Zero(t, w.deductCalls+w.restoreCalls)
		})
	}
}

func TestRefundInFlightQueryCannotRaceTerminalResponse(t *testing.T) {
	ctx := context.Background()
	client := newPaymentConfigServiceTestClient(t)
	o := createCompletedRefundableOrderForTest(t, ctx, client, "active")
	w := &refundHoldWallet{balance: 100}
	s := &PaymentService{entClient: client, userRepo: w.repo(o.UserID), loadBalancer: &captureLoadBalancer{}}
	prov := &recoveryRefundProvider{status: "success", queryStatus: "failed", onRefund: func() {
		_, err := s.QueryAndFinalizeRefund(ctx, o.ID)
		require.Equal(t, "REFUND_IN_PROGRESS", infraerrors.Reason(err))
	}}
	t.Cleanup(replacePaymentProviderFactoryForTest(t, prov))
	result, err := s.ExecuteRefund(ctx, prepareRecoveryRefund(t, s, o, 100))
	require.NoError(t, err)
	require.True(t, result.Success)
	require.Zero(t, w.balance)
	require.Zero(t, prov.queries)
	require.Zero(t, w.restoreCalls)
}

func TestRefundAbandonedDispatchReconcilesActualHold(t *testing.T) {
	ctx := context.Background()
	client := newPaymentConfigServiceTestClient(t)
	o := createCompletedRefundableOrderForTest(t, ctx, client, "abandoned")
	require.NoError(t, client.PaymentOrder.UpdateOneID(o.ID).SetStatus(OrderStatusRefunding).SetRefundAmount(40).Exec(ctx))
	sent := time.Now().UTC().Add(-time.Hour)
	require.NoError(t, client.PaymentAuditLog.Create().SetOrderID(strconv.FormatInt(o.ID, 10)).
		SetAction("REFUNDING").SetCreatedAt(sent).SetDetail(`{"refundAmount":40,"gatewayAmount":24,"deductionHeld":true,"deductionType":"balance","balanceDeducted":19}`).Exec(ctx))
	w := &refundHoldWallet{}
	s := &PaymentService{entClient: client, userRepo: w.repo(o.UserID), loadBalancer: &captureLoadBalancer{}}
	prov := &recoveryRefundProvider{queryStatus: "failed"}
	t.Cleanup(replacePaymentProviderFactoryForTest(t, prov))
	result, err := s.QueryAndFinalizeRefund(ctx, o.ID)
	require.NoError(t, err)
	require.False(t, result.Success)
	require.True(t, sent.Equal(prov.lastQuery.RequestedAt))
	require.Equal(t, "24.00", prov.lastQuery.Amount)
	require.Equal(t, 19.0, w.balance)
	require.Equal(t, 1, w.restoreCalls)
	require.Zero(t, prov.requests)
}

func TestRefundLegacyPartialSuccessCorrectsFullTermHold(t *testing.T) {
	ctx := context.Background()
	prov := &recoveryRefundProvider{queryStatus: "success"}
	s, o, sub := newRefundSubscriptionFixture(t, prov)
	client := s.entClient
	require.NoError(t, client.PaymentOrder.UpdateOneID(o.ID).SetStatus(OrderStatusRefundPending).SetRefundAmount(10).Exec(ctx))
	require.NoError(t, client.UserSubscription.UpdateOneID(sub.ID).SetDeletedAt(time.Now().Add(-time.Second)).Exec(ctx))
	require.NoError(t, createPaymentAuditLogTx(ctx, client, o.ID, "REFUND_PENDING", map[string]any{
		"deductionHeld": true, "deductionType": payment.DeductionTypeSubscription, "subscriptionID": sub.ID,
		"subDaysDeducted": 30, "refundID": "rf_recovery",
	}))
	res, err := s.QueryAndFinalizeRefund(ctx, o.ID)
	require.NoError(t, err)
	require.True(t, res.Success)
	require.Equal(t, 3, res.SubDaysDeducted)
	saved, err := client.UserSubscription.Get(ctx, sub.ID)
	require.NoError(t, err)
	require.True(t, saved.ExpiresAt.Equal(sub.ExpiresAt.Add(-72*time.Hour)))
	require.Equal(t, SubscriptionStatusActive, saved.Status)
}

func TestRefundAtomicDispatchAbortBeforeGateway(t *testing.T) {
	ctx := context.Background()
	client := newPaymentConfigServiceTestClient(t)
	o := createCompletedRefundableOrderForTest(t, ctx, client, "dispatch-abort")
	require.NoError(t, client.User.UpdateOneID(o.UserID).SetBalance(100).Exec(ctx))
	_, err := client.ExecContext(ctx, `CREATE TRIGGER fail_dispatch BEFORE INSERT ON payment_audit_logs
		WHEN NEW.action = 'REFUNDING' BEGIN SELECT RAISE(ABORT, 'lost intent'); END`)
	require.NoError(t, err)
	prov := &recoveryRefundProvider{status: "success"}
	t.Cleanup(replacePaymentProviderFactoryForTest(t, prov))
	repo := &mockUserRepo{
		getByIDUser: &User{ID: o.UserID, Balance: 100},
		deductAvailableBalanceFn: func(ctx context.Context, id int64, amount float64) (float64, error) {
			return amount, dbent.TxFromContext(ctx).User.UpdateOneID(id).AddBalance(-amount).Exec(ctx)
		},
	}
	s := &PaymentService{entClient: client, userRepo: repo, loadBalancer: &captureLoadBalancer{}}
	_, err = s.ExecuteRefund(ctx, prepareRecoveryRefund(t, s, o, 40))
	require.ErrorContains(t, err, "lost intent")
	require.Zero(t, prov.requests)
	saved, err := client.PaymentOrder.Get(ctx, o.ID)
	require.NoError(t, err)
	require.Equal(t, OrderStatusCompleted, saved.Status)
	u, err := client.User.Get(ctx, o.UserID)
	require.NoError(t, err)
	require.Equal(t, 100.0, u.Balance)
}

func TestExecuteRefundRejectsExcessWithFullGatewayAmount(t *testing.T) {
	ctx := context.Background()
	client := newPaymentConfigServiceTestClient(t)
	o := createCompletedRefundableOrderForTest(t, ctx, client, "excess-plan")
	o, err := client.PaymentOrder.UpdateOneID(o.ID).SetAmount(20).SetPayAmount(20.40).Save(ctx)
	require.NoError(t, err)
	wallet := &refundHoldWallet{balance: 100}
	prov := &recoveryRefundProvider{status: payment.ProviderStatusSuccess}
	t.Cleanup(replacePaymentProviderFactoryForTest(t, prov))
	s := &PaymentService{entClient: client, userRepo: wallet.repo(o.UserID), loadBalancer: &captureLoadBalancer{}}

	plan := prepareRecoveryRefund(t, s, o, 0)
	require.Equal(t, 20.40, plan.GatewayAmount)
	plan.RefundAmount = 20.01
	_, err = s.ExecuteRefund(ctx, plan)
	require.Equal(t, "INVALID_AMOUNT", infraerrors.Reason(err))
	require.Zero(t, prov.requests)
	require.Zero(t, wallet.deductCalls)
	require.Zero(t, countRefundAuditsForTest(t, ctx, client, o.ID, "REFUNDING"))
	saved, err := client.PaymentOrder.Get(ctx, o.ID)
	require.NoError(t, err)
	require.Equal(t, OrderStatusCompleted, saved.Status)
	require.Zero(t, saved.RefundAmount)

	res, err := s.ExecuteRefund(ctx, prepareRecoveryRefund(t, s, o, 0))
	require.NoError(t, err)
	require.True(t, res.Success)
	require.Equal(t, 1, prov.requests)
	require.Equal(t, "20.40", prov.lastRequest.Amount)
	require.Equal(t, 80.0, wallet.balance)
}

func TestRefundExactAmountAndTerm(t *testing.T) {
	ctx := context.Background()
	prov := &recoveryRefundProvider{status: "pending", queryStatus: "success"}
	s, o, sub := newRefundSubscriptionFixture(t, prov)
	o, err := s.entClient.PaymentOrder.UpdateOneID(o.ID).SetAmount(10).SetPayAmount(10).Save(ctx)
	require.NoError(t, err)
	end := sub.ExpiresAt.Add(36 * 24 * time.Hour)
	require.NoError(t, s.entClient.UserSubscription.UpdateOneID(sub.ID).SetExpiresAt(end).Exec(ctx))
	for _, invalid := range []float64{1.005, 9.999, 10.001, -1.005} {
		_, _, err = s.PrepareRefund(ctx, o.ID, invalid, "precision", true, true)
		require.Equal(t, "INVALID_AMOUNT", infraerrors.Reason(err))
	}
	_, _, err = s.PrepareRefund(ctx, o.ID, 10.01, "over", true, true)
	require.Equal(t, "REFUND_AMOUNT_EXCEEDED", infraerrors.Reason(err))
	require.Zero(t, calculateGatewayRefundAmount(10, 10, 9.99, "JPY"), "unrepresentable partial refund")
	require.Equal(t, 10.0, prepareRecoveryRefund(t, s, o, 0).GatewayAmount)
	bad := prepareRecoveryRefund(t, s, o, 9.99)
	bad.GatewayAmount = 10
	_, err = s.ExecuteRefund(ctx, bad)
	require.Equal(t, "INVALID_AMOUNT", infraerrors.Reason(err))
	require.Zero(t, prov.requests)
	_, err = s.ExecuteRefund(ctx, prepareRecoveryRefund(t, s, o, 9.99))
	require.NoError(t, err)
	require.Equal(t, "9.99", prov.lastRequest.Amount)
	res, err := s.QueryAndFinalizeRefund(ctx, o.ID)
	require.NoError(t, err)
	require.True(t, res.Success)
	require.Equal(t, "9.99", prov.lastQuery.Amount)
	saved, err := s.entClient.PaymentOrder.Get(ctx, o.ID)
	require.NoError(t, err)
	require.Equal(t, 9.99, saved.RefundAmount)
	require.Equal(t, OrderStatusPartiallyRefunded, saved.Status)
	current, err := s.entClient.UserSubscription.Get(ctx, sub.ID)
	require.NoError(t, err)
	require.Equal(t, 30*24*time.Hour*999/1000, end.Sub(current.ExpiresAt))
}

func TestRefundConflictingFullGatewayReceiptRequiresReview(t *testing.T) {
	ctx := context.Background()
	prov := &recoveryRefundProvider{queryStatus: "success"}
	s, o, sub := newRefundSubscriptionFixture(t, prov)
	require.NoError(t, s.entClient.PaymentOrder.UpdateOneID(o.ID).SetStatus(OrderStatusRefunding).
		SetAmount(10).SetPayAmount(10).SetRefundAmount(9.99).Exec(ctx))
	require.NoError(t, createPaymentAuditLogTx(ctx, s.entClient, o.ID, "REFUND_CONFIRMED", refundPendingAuditDetail{
		RefundAmount: 9.99, GatewayAmount: 10, DeductionType: payment.DeductionTypeSubscription, SubscriptionID: sub.ID,
		Subscription: &refundSubscriptionTerm{StartsAt: sub.StartsAt, ExpiresAt: sub.ExpiresAt, Status: sub.Status,
			Target: sub.ExpiresAt.Add(-30 * 24 * time.Hour * 999 / 1000)},
	}))
	for _, automatic := range []bool{true, false} {
		_, err := s.queryAndFinalizeRefund(ctx, o.ID, automatic)
		require.Equal(t, "REFUND_RECONCILIATION_REQUIRED", infraerrors.Reason(err))
	}
	current, err := s.entClient.UserSubscription.Get(ctx, sub.ID)
	require.NoError(t, err)
	require.True(t, sub.ExpiresAt.Equal(current.ExpiresAt))
	require.Zero(t, prov.requests+prov.queries)
	require.Zero(t, countRefundAuditsForTest(t, ctx, s.entClient, o.ID, "REFUND_SUCCESS"))
}

func TestRefundPendingCannotAffectReplacementTerm(t *testing.T) {
	for _, status := range []string{"success", "failed"} {
		t.Run(status, func(t *testing.T) {
			ctx := context.Background()
			prov := &recoveryRefundProvider{status: "pending", queryStatus: status}
			s, o, sub := newRefundSubscriptionFixture(t, prov)
			_, err := s.ExecuteRefund(ctx, prepareRecoveryRefund(t, s, o, 10))
			require.NoError(t, err)
			d, err := s.latestRefundPendingDetail(ctx, o.ID)
			require.NoError(t, err)
			require.True(t, sub.StartsAt.Equal(d.Subscription.StartsAt))
			start := time.Now().UTC().Truncate(time.Microsecond)
			end := start.AddDate(0, 0, 30)
			require.NoError(t, s.entClient.UserSubscription.UpdateOneID(sub.ID).
				SetStartsAt(start).SetExpiresAt(end).SetDailyUsageUsd(2).Exec(ctx))
			res, err := s.queryAndFinalizeRefund(ctx, o.ID, true)
			require.NoError(t, err)
			require.NotNil(t, res)
			require.Equal(t, status == "success", res.Success)
			require.Zero(t, res.SubDaysDeducted)
			saved, err := s.entClient.UserSubscription.Get(ctx, sub.ID)
			require.NoError(t, err)
			require.True(t, start.Equal(saved.StartsAt))
			require.True(t, end.Equal(saved.ExpiresAt))
			require.Equal(t, 2.0, saved.DailyUsageUsd)
			require.Equal(t, SubscriptionStatusActive, saved.Status)
		})
	}
}

func TestRefundLegacyHeldDaysCannotCreditRenewedRow(t *testing.T) {
	ctx := context.Background()
	prov := &recoveryRefundProvider{queryStatus: "failed"}
	s, o, sub := newRefundSubscriptionFixture(t, prov)
	require.NoError(t, s.entClient.PaymentOrder.UpdateOneID(o.ID).SetStatus(OrderStatusRefundPending).SetRefundAmount(10).Exec(ctx))
	require.NoError(t, createPaymentAuditLogTx(ctx, s.entClient, o.ID, "REFUND_PENDING", map[string]any{
		"refundID": "rf_recovery", "deductionHeld": true, "deductionType": payment.DeductionTypeSubscription,
		"subscriptionID": sub.ID, "subDaysDeducted": 30,
	}))
	start := time.Now().UTC().Truncate(time.Microsecond)
	end := start.AddDate(0, 0, 30)
	require.NoError(t, s.entClient.UserSubscription.UpdateOneID(sub.ID).SetStartsAt(start).SetExpiresAt(end).Exec(ctx))
	res, err := s.QueryAndFinalizeRefund(ctx, o.ID)
	require.NoError(t, err)
	require.Contains(t, res.Warning, "rollback failed")
	_, err = s.QueryAndFinalizeRefund(ctx, o.ID)
	require.ErrorContains(t, err, "replacement subscription")
	// Before legacyHeldAt was persisted, the failure event could postdate
	// the new term; it must still use the original pending audit.
	require.NoError(t, createPaymentAuditLogTx(ctx, s.entClient, o.ID, "REFUND_ROLLBACK_FAILED", map[string]any{
		"deductionHeld": true, "deductionType": payment.DeductionTypeSubscription,
		"subscriptionID": sub.ID, "subDaysDeducted": 30,
	}))
	_, err = s.QueryAndFinalizeRefund(ctx, o.ID)
	require.ErrorContains(t, err, "replacement subscription")
	require.Equal(t, 1, prov.queries)
	saved, err := s.entClient.UserSubscription.Get(ctx, sub.ID)
	require.NoError(t, err)
	require.True(t, end.Equal(saved.ExpiresAt))
}

func TestRefundSubmissionFailureClassification(t *testing.T) {
	for _, tc := range []struct {
		name, event string
		err         error
	}{
		{"authentication", "REFUND_NOT_SUBMITTED", payment.ErrRefundNotSubmitted},
		{"rejection", "REFUND_DECLINED", payment.ErrRefundRejected},
		{"lost response", "REFUND_PENDING", context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			client := newPaymentConfigServiceTestClient(t)
			o := createCompletedRefundableOrderForTest(t, ctx, client, "submission")
			w := &refundHoldWallet{balance: 100}
			s := &PaymentService{entClient: client, userRepo: w.repo(o.UserID), loadBalancer: &captureLoadBalancer{}}
			var dispatched time.Time
			prov := &recoveryRefundProvider{submitErr: tc.err, queryStatus: "pending", onRefund: func() { dispatched = time.Now() }}
			t.Cleanup(replacePaymentProviderFactoryForTest(t, prov))
			res, err := s.ExecuteRefund(ctx, prepareRecoveryRefund(t, s, o, 40))
			require.NoError(t, err)
			require.False(t, res.Success)
			require.Equal(t, 1, countRefundAuditsForTest(t, ctx, client, o.ID, tc.event))
			saved, err := client.PaymentOrder.Get(ctx, o.ID)
			require.NoError(t, err)
			if tc.event == "REFUND_PENDING" {
				require.Equal(t, OrderStatusRefundPending, saved.Status)
				require.Equal(t, 60.0, w.balance)
				_, _, err = s.PrepareRefund(ctx, o.ID, 40, "again", true, true)
				require.Equal(t, "INVALID_STATUS", infraerrors.Reason(err))
				_, err = s.QueryAndFinalizeRefund(ctx, o.ID)
				require.NoError(t, err)
				require.False(t, prov.lastQuery.RequestedAt.IsZero())
				require.False(t, prov.lastQuery.RequestedAt.After(dispatched))
			} else {
				require.Equal(t, OrderStatusCompleted, saved.Status)
				require.Zero(t, saved.RefundAmount)
				require.Equal(t, 100.0, w.balance)
				require.Equal(t, 1, w.restoreCalls)
				require.Zero(t, countRefundAuditsForTest(t, ctx, client, o.ID, "REFUND_PENDING"))
			}
			require.Equal(t, 1, prov.requests)
		})
	}
}
