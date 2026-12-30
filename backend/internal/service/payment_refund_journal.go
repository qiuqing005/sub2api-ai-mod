package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"entgo.io/ent/dialect"
	"entgo.io/ent/dialect/sql"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/ent/paymentauditlog"
	"github.com/Wei-Shaw/sub2api/ent/paymentorder"
	"github.com/Wei-Shaw/sub2api/ent/predicate"
	"github.com/Wei-Shaw/sub2api/internal/payment"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

// Match both status and revision: a slow query from an earlier failed
// attempt must not settle a later attempt that happens to be pending too.
func (s *PaymentService) refundTx(ctx context.Context, p *RefundPlan, status string,
	fn func(context.Context, *dbent.Client, *RefundPlan) error,
) error {
	tx, err := s.entClient.Tx(ctx)
	if err != nil {
		return fmt.Errorf("begin refund: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	txCtx := dbent.NewTxContext(ctx, tx)
	q := tx.PaymentOrder.Query().Where(paymentorder.IDEQ(p.OrderID))
	if paymentAuditDialect(tx.Client()) != dialect.SQLite {
		q.ForUpdate()
	}
	current, err := q.Only(txCtx)
	if err != nil {
		return fmt.Errorf("lock refund: %w", err)
	}
	if current.Status != p.Order.Status || !current.UpdatedAt.Equal(p.Order.UpdatedAt) {
		return infraerrors.Conflict("CONFLICT", "order status changed")
	}
	next := *p
	next.Order, err = tx.PaymentOrder.UpdateOneID(p.OrderID).SetStatus(status).Save(txCtx)
	if err != nil {
		return fmt.Errorf("claim refund: %w", err)
	}
	if err := fn(txCtx, tx.Client(), &next); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit refund: %w", err)
	}
	next.Order.Unwrap()
	*p = next
	return nil
}

func (s *PaymentService) beginRefund(ctx context.Context, p *RefundPlan) error {
	if p == nil || p.Order == nil || p.Order.ID != p.OrderID ||
		!psSliceContains([]string{OrderStatusCompleted, OrderStatusRefundRequested, OrderStatusRefundFailed}, p.Order.Status) {
		return infraerrors.Conflict("CONFLICT", "invalid refund plan")
	}
	alreadyHeld := p.deductionHeld
	err := s.refundTx(ctx, p, OrderStatusRefunding, func(ctx context.Context, client *dbent.Client, next *RefundPlan) error {
		o := next.Order
		// Gateway rounding tolerance must not raise the order's refund limit.
		if next.RefundAmount > o.Amount || next.GatewayAmount <= 0 ||
			next.GatewayAmount != calculateGatewayRefundAmount(o.Amount, o.PayAmount, next.RefundAmount, PaymentOrderCurrency(o)) {
			return infraerrors.BadRequest("INVALID_AMOUNT", "refund plan does not match order amount")
		}
		next.restoreStatus = p.Order.Status
		if !alreadyHeld {
			if next.DeductionType == payment.DeductionTypeSubscription {
				if err := s.snapshotRefundSubscription(ctx, next); err != nil {
					return err
				}
			} else {
				if err := s.applyRefundFinalDeduction(ctx, next); err != nil {
					return err
				}
				next.deductionHeld = true
			}
		}
		next.dispatchedAt = time.Now().UTC()
		return saveRefundCheckpoint(ctx, client, next, "REFUNDING")
	})
	if err == nil && !alreadyHeld && p.DeductionType == payment.DeductionTypeBalance {
		s.invalidateRefundDeduction(ctx, p)
	}
	return err
}

func saveRefundCheckpoint(ctx context.Context, client *dbent.Client, p *RefundPlan, action string) error {
	o, err := client.PaymentOrder.UpdateOneID(p.OrderID).
		SetRefundAmount(p.RefundAmount).SetRefundReason(p.Reason).SetForceRefund(p.Force).
		ClearRefundAt().ClearFailedAt().ClearFailedReason().Save(ctx)
	if err != nil {
		return fmt.Errorf("save refund details: %w", err)
	}
	p.Order = o
	return createPaymentAuditLogTx(ctx, client, p.OrderID, action, p.auditDetail())
}

func (p *RefundPlan) auditDetail() refundPendingAuditDetail {
	return refundPendingAuditDetail{
		RefundID: p.refundID, DispatchedAt: p.dispatchedAt, RefundAmount: p.RefundAmount, GatewayAmount: p.GatewayAmount,
		Reason: p.Reason, Force: p.Force, RestoreStatus: p.restoreStatus,
		DeductionHeld: p.deductionHeld, DeductionType: p.DeductionType,
		BalanceDeducted: p.BalanceToDeduct, SubDaysDeducted: p.SubDaysToDeduct,
		SubscriptionID: p.SubscriptionID, Subscription: p.subscription, LegacyHeldAt: p.legacyHeldAt,
	}
}

// Migration 131 makes (order_id, action) unique. Keep the original action
// for the first attempt and append the previous event ID on retries.
func latestRefundEvent(ctx context.Context, client *dbent.Client, oid int64, actions ...string) (*dbent.PaymentAuditLog, error) {
	match := []predicate.PaymentAuditLog{paymentauditlog.ActionIn(actions...)}
	for _, action := range actions {
		match = append(match, paymentauditlog.ActionHasPrefix(action+":"))
	}
	entry, err := client.PaymentAuditLog.Query().
		Where(paymentauditlog.OrderIDEQ(strconv.FormatInt(oid, 10)), paymentauditlog.Or(match...)).
		Order(paymentauditlog.ByID(sql.OrderDesc())).First(ctx)
	if dbent.IsNotFound(err) {
		return nil, nil
	}
	return entry, err
}

func createPaymentAuditLogTx(ctx context.Context, client *dbent.Client, oid int64, action string, detail any) error {
	last, err := latestRefundEvent(ctx, client, oid, action)
	if err != nil {
		return fmt.Errorf("load %s audit: %w", action, err)
	}
	if last != nil {
		action += ":" + strconv.FormatInt(last.ID, 10)
	}
	raw, err := json.Marshal(detail)
	if err != nil {
		return fmt.Errorf("marshal %s audit: %w", action, err)
	}
	if _, err := client.PaymentAuditLog.Create().SetOrderID(strconv.FormatInt(oid, 10)).
		SetAction(action).SetDetail(string(raw)).SetOperator("admin").Save(ctx); err != nil {
		return fmt.Errorf("write %s audit: %w", action, err)
	}
	return nil
}

func parseRefundDetail(entry *dbent.PaymentAuditLog) (refundPendingAuditDetail, error) {
	d := refundPendingAuditDetail{DeductionRollbackOK: true}
	if entry == nil {
		return d, nil
	}
	if err := json.Unmarshal([]byte(entry.Detail), &d); err != nil {
		return d, fmt.Errorf("parse refund audit: %w", err)
	}
	d.RefundID = strings.TrimSpace(d.RefundID)
	d.requestedAt = entry.CreatedAt
	return d, nil
}

// Only an outstanding hold can be reused. A historic failure is not proof
// that the funds are still withheld, or that the amount was the full order.
func (s *PaymentService) outstandingRefundHold(ctx context.Context, o *dbent.PaymentOrder) (*refundPendingAuditDetail, error) {
	entry, err := latestRefundEvent(ctx, s.entClient, o.ID, "REFUND_ROLLBACK_FAILED", "REFUND_RETURNED")
	if err != nil || entry == nil || strings.HasPrefix(entry.Action, "REFUND_RETURNED") {
		return nil, err
	}
	d, err := parseRefundDetail(entry)
	if err != nil {
		return nil, err
	}
	if d.RefundAmount == 0 {
		d.RefundAmount = o.RefundAmount
	}
	if d.DeductionType == "" && d.BalanceDeducted > 0 {
		d.DeductionType = payment.DeductionTypeBalance
	}
	d.DeductionHeld = true
	if d.DeductionType == payment.DeductionTypeBalance && o.OrderType == payment.OrderTypeBalance &&
		d.BalanceDeducted > 0 && d.BalanceDeducted <= o.Amount {
		return &d, nil
	}
	if d.DeductionType == payment.DeductionTypeSubscription && o.OrderType == payment.OrderTypeSubscription &&
		d.SubscriptionID > 0 && d.SubDaysDeducted > 0 {
		if d.LegacyHeldAt.IsZero() && (d.Subscription == nil || d.Subscription.StartsAt.IsZero()) {
			// The failed compensation may have happened after renewal. Its own
			// timestamp cannot prove which cycle originally held the days.
			pending, err := s.latestRefundPendingDetail(ctx, o.ID)
			if err != nil {
				return nil, err
			}
			if !pending.DeductionHeld || pending.SubscriptionID != d.SubscriptionID ||
				pending.SubDaysDeducted != d.SubDaysDeducted || pending.requestedAt.After(entry.CreatedAt) {
				return nil, errors.New("cannot identify original subscription hold; verify manually")
			}
			d.LegacyHeldAt = pending.requestedAt
		}
		return &d, nil
	}
	return nil, errors.New("cannot verify outstanding refund deduction; please reconcile manually")
}
