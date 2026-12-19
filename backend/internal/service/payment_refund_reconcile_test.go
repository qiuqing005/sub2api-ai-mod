//go:build unit

package service

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/payment"
	"github.com/stretchr/testify/require"
)

func TestRefundSweepBoundedRotatesAndRespectsCooldown(t *testing.T) {
	ctx := context.Background()
	client := newPaymentConfigServiceTestClient(t)
	prov := &recoveryRefundProvider{queryStatus: "pending"}
	t.Cleanup(replacePaymentProviderFactoryForTest(t, prov))
	s := &PaymentService{entClient: client, loadBalancer: &captureLoadBalancer{}}
	job := NewPaymentOrderExpiryService(s, time.Minute)
	now := time.Now().UTC()
	for i := 0; i < refundSweepLimit+1; i++ {
		o := createPendingRefundOrderWithDetailForTest(t, ctx, client, "sweep-"+strconv.Itoa(i),
			`{"refundID":"rf_recovery","refundAmount":100,"deductionHeld":true,"deductionType":"none"}`)
		require.NoError(t, client.PaymentOrder.UpdateOneID(o.ID).SetUpdatedAt(now.Add(-time.Hour)).Exec(ctx))
	}
	job.runOnce()
	require.Equal(t, refundSweepLimit, prov.queries)
	job.runOnce()
	require.Equal(t, refundSweepLimit, prov.queries)
	job.reconcileRefunds(now.Add(refundSweepInterval + time.Minute))
	require.Equal(t, refundSweepLimit+1, prov.queries)
	require.Zero(t, prov.requests)
}

func TestRefundSweepSkipsUnprovenOrdersAndReplaysOnlyKnownOutcomes(t *testing.T) {
	ctx := context.Background()
	client := newPaymentConfigServiceTestClient(t)
	old := time.Now().UTC().Add(-time.Hour)
	prov := &recoveryRefundProvider{queryStatus: "success"}
	t.Cleanup(replacePaymentProviderFactoryForTest(t, prov))
	w := &refundHoldWallet{balance: 0}
	s := &PaymentService{entClient: client, loadBalancer: &captureLoadBalancer{}, userRepo: w.repo(1)}
	cache := &fakeLeaderLockCache{}
	job := NewPaymentOrderExpiryService(s, time.Minute)
	job.SetLeaderLock(cache, nil)
	peer := NewPaymentOrderExpiryService(s, time.Minute)
	peer.SetLeaderLock(cache, nil)

	legacy := createCompletedRefundableOrderForTest(t, ctx, client, "legacy-unproven")
	require.NoError(t, client.PaymentOrder.UpdateOneID(legacy.ID).SetStatus(OrderStatusRefunding).
		SetRefundAmount(100).SetUpdatedAt(old).Exec(ctx))
	unknown := createPendingRefundOrderWithDetailForTest(t, ctx, client, "unknown-hold", `{"refundID":"rf_recovery"}`)
	require.NoError(t, client.PaymentOrder.UpdateOneID(unknown.ID).SetUpdatedAt(old).Exec(ctx))
	receipt := createCompletedRefundableOrderForTest(t, ctx, client, "confirmed")
	require.NoError(t, client.PaymentOrder.UpdateOneID(receipt.ID).SetStatus(OrderStatusRefunding).
		SetRefundAmount(40).SetUpdatedAt(old).Exec(ctx))
	d := refundPendingAuditDetail{
		RefundAmount: 40, GatewayAmount: 40, DeductionType: payment.DeductionTypeBalance,
		DeductionHeld: true, BalanceDeducted: 19,
	}
	require.NoError(t, createPaymentAuditLogTx(ctx, client, receipt.ID, "REFUND_CONFIRMED", d))
	failed := createCompletedRefundableOrderForTest(t, ctx, client, "failed")
	require.NoError(t, client.PaymentOrder.UpdateOneID(failed.ID).SetStatus(OrderStatusRefundFailed).
		SetRefundAmount(40).SetUpdatedAt(old).Exec(ctx))
	require.NoError(t, createPaymentAuditLogTx(ctx, client, failed.ID, "REFUND_ROLLBACK_FAILED", d))
	dispatch := createCompletedRefundableOrderForTest(t, ctx, client, "dispatch")
	require.NoError(t, client.PaymentOrder.UpdateOneID(dispatch.ID).SetStatus(OrderStatusRefunding).
		SetRefundAmount(40).SetUpdatedAt(old).Exec(ctx))
	require.NoError(t, client.PaymentAuditLog.Create().SetOrderID(strconv.FormatInt(dispatch.ID, 10)).
		SetAction("REFUNDING").SetCreatedAt(old).SetDetail(`{"refundAmount":40,"gatewayAmount":40,"deductionType":"none","deductionHeld":true}`).Exec(ctx))
	job.runOnce()
	peer.runOnce()
	require.Equal(t, job.instanceID, cache.heldBy(refundSweepKey))
	require.True(t, peer.nextRefundCheck.IsZero())
	require.Equal(t, 1, prov.queries)
	require.Equal(t, dispatch.PaymentTradeNo, prov.lastQuery.TradeNo)
	require.Zero(t, prov.requests)
	require.Zero(t, w.deductCalls)
	require.Equal(t, 1, w.restoreCalls)
	require.Equal(t, 19.0, w.balance)
	for id, status := range map[int64]string{
		legacy.ID: OrderStatusRefunding, unknown.ID: OrderStatusRefundPending, failed.ID: OrderStatusRefundFailed,
		receipt.ID: OrderStatusPartiallyRefunded, dispatch.ID: OrderStatusPartiallyRefunded,
	} {
		o, err := client.PaymentOrder.Get(ctx, id)
		require.NoError(t, err)
		require.Equal(t, status, o.Status, "order %d", id)
	}
}
