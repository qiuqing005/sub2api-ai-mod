package service

import (
	"context"
	"log/slog"
	"time"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/ent/paymentorder"
	"github.com/Wei-Shaw/sub2api/internal/payment"
)

const (
	refundSweepInterval = 5 * time.Minute
	refundSweepLimit    = 20
	refundSweepKey      = "payment:refund:sweep:cooldown"
)

func (s *PaymentOrderExpiryService) reconcileRefunds(now time.Time) {
	if now.Before(s.nextRefundCheck) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), expiryCheckTimeout)
	defer cancel()
	if s.lockCache != nil {
		// Unlike the enclosing leader lock this is a cooldown. Let the TTL
		// expire so a different leader cannot poll again on the next tick.
		ok, err := s.lockCache.TryAcquireLeaderLock(ctx, refundSweepKey, s.instanceID, refundSweepInterval)
		if err == nil && !ok {
			return
		}
	}
	s.nextRefundCheck = now.Add(refundSweepInterval)
	ids, err := s.paymentSvc.entClient.PaymentOrder.Query().Where(
		paymentorder.IDGT(s.refundCursor), paymentorder.RefundAmountGT(0),
		paymentorder.StatusIn(OrderStatusRefunding, OrderStatusRefundPending, OrderStatusRefundFailed),
		paymentorder.UpdatedAtLT(now.Add(-refundProviderTimeout-refundSettleTimeout)),
	).Order(dbent.Asc(paymentorder.FieldID)).Limit(refundSweepLimit).IDs(ctx)
	if err != nil {
		slog.Warn("query unresolved refunds", "error", err)
		return
	}
	for _, id := range ids {
		if ctx.Err() != nil {
			return
		}
		s.refundCursor = id
		orderCtx, stop := context.WithTimeout(ctx, 5*time.Second)
		_, err := s.paymentSvc.queryAndFinalizeRefund(orderCtx, id, true)
		stop()
		if err != nil {
			slog.Warn("refund reconciliation deferred", "orderID", id, "error", err)
		}
	}
	if len(ids) < refundSweepLimit {
		s.refundCursor = 0
	}
}

// Automatic work requires an explicit instruction for the ledger, including
// an explicit "none". Never reconstruct an old hold from an order price.
func (d refundPendingAuditDetail) canAutoReconcile(o *dbent.PaymentOrder, action string) bool {
	if action == "" || o.RefundAmount <= 0 || o.RefundAmount > o.Amount || d.RefundAmount != o.RefundAmount {
		return false
	}
	// Pre-journal pending records can still identify a specific provider
	// refund by ID. Old REFUNDING rows lack that binding.
	if d.GatewayAmount <= 0 && !(action == "REFUND_PENDING" && d.RefundID != "") {
		return false
	}
	switch action {
	case "REFUND_CONFIRMED", "REFUND_DECLINED", "REFUND_NOT_SUBMITTED", "REFUND_ROLLBACK_FAILED":
		// Local completion only. No live provider is required.
	case "REFUNDING", "REFUND_PENDING":
		if o.Status != action || o.PaymentTradeNo == "" {
			return false
		}
	default:
		return false
	}
	switch d.DeductionType {
	case payment.DeductionTypeNone:
		return d.DeductionHeld && d.BalanceDeducted == 0 && d.SubDaysDeducted == 0
	case payment.DeductionTypeBalance:
		return o.OrderType == payment.OrderTypeBalance && d.DeductionHeld &&
			d.BalanceDeducted >= 0 && d.BalanceDeducted <= d.RefundAmount
	case payment.DeductionTypeSubscription:
		return o.OrderType == payment.OrderTypeSubscription && d.SubscriptionID > 0 &&
			!d.DeductionHeld && d.Subscription != nil &&
			d.Subscription.ExpiresAt.Sub(d.Subscription.Target) == refundTermDuration(o, d.RefundAmount)
	default:
		return false
	}
}
