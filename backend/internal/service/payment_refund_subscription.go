package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"entgo.io/ent/dialect"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/ent/schema/mixins"
	"github.com/Wei-Shaw/sub2api/ent/usersubscription"
	"github.com/Wei-Shaw/sub2api/internal/payment"
	"github.com/shopspring/decimal"
)

// Keep the exact term, not just a count of days. An order may have been
// partially consumed or another order may have renewed the same row.
type refundSubscriptionTerm struct {
	StartsAt  time.Time `json:"startsAt"`
	ExpiresAt time.Time `json:"expiresAt"`
	Status    string    `json:"status"`
	Target    time.Time `json:"target"`
}

// A renewal after expiry reuses the row ID but resets starts_at. Older
// holds have no start snapshot, so a later start rules out that term.
func (p *RefundPlan) matchesRefundTerm(start time.Time) bool {
	if snap := p.subscription; snap != nil && !snap.StartsAt.IsZero() {
		return start.Equal(snap.StartsAt)
	}
	return (p.legacyHeldAt.IsZero() || !start.After(p.legacyHeldAt)) &&
		(p.Order.CompletedAt == nil || !start.After(*p.Order.CompletedAt))
}

func refundTermDuration(o *dbent.PaymentOrder, amount float64) time.Duration {
	if o.SubscriptionDays == nil || *o.SubscriptionDays <= 0 || o.Amount <= 0 || amount <= 0 {
		return 0
	}
	term := time.Duration(min(*o.SubscriptionDays, MaxValidityDays)) * 24 * time.Hour
	// The DB stores microseconds. Round down so a near-full refund never
	// consumes a whole term just because the result is exposed in whole days.
	micros, _ := decimal.NewFromInt(term.Microseconds()).Mul(decimal.NewFromFloat(min(amount, o.Amount))).
		QuoRem(decimal.NewFromFloat(o.Amount), 0)
	return time.Duration(micros.IntPart()) * time.Microsecond
}

func (s *PaymentService) lockRefundSubscription(ctx context.Context, p *RefundPlan) (*UserSubscription, error) {
	if s.subscriptionSvc == nil || p.Order == nil || p.Order.SubscriptionGroupID == nil || p.SubscriptionID <= 0 {
		return nil, ErrSubscriptionNotFound
	}
	sub, err := s.subscriptionSvc.userSubRepo.GetByIDForUpdate(ctx, p.SubscriptionID)
	if err != nil {
		return nil, err
	}
	if sub == nil || sub.ID != p.SubscriptionID || sub.UserID != p.Order.UserID ||
		sub.GroupID != *p.Order.SubscriptionGroupID || sub.DeletedAt != nil {
		return nil, errors.New("refund subscription no longer matches order")
	}
	return sub, nil
}

func (s *PaymentService) snapshotRefundSubscription(ctx context.Context, p *RefundPlan) error {
	sub, err := s.lockRefundSubscription(ctx, p)
	if err != nil {
		return err
	}
	if sub.Status != SubscriptionStatusActive || !sub.ExpiresAt.After(time.Now()) {
		return ErrSubscriptionExpired
	}
	if !p.matchesRefundTerm(sub.StartsAt) {
		return errors.New("subscription was replaced after order fulfillment")
	}
	term := refundTermDuration(p.Order, p.RefundAmount)
	if term <= 0 {
		return errors.New("invalid refund subscription term")
	}
	p.subscription = &refundSubscriptionTerm{
		StartsAt: sub.StartsAt, ExpiresAt: sub.ExpiresAt, Status: sub.Status, Target: sub.ExpiresAt.Add(-term),
	}
	return nil
}

// A pending subscription refund has no destructive side effect. Apply the
// shortening only in the same transaction as REFUND_SUCCESS. Never delete
// the row, reset quota windows, or consume time added after the request.
func (s *PaymentService) settleRefundSubscription(ctx context.Context, p *RefundPlan) error {
	sub, err := s.lockRefundSubscription(ctx, p)
	if err != nil {
		return err
	}
	snap := p.subscription
	if snap == nil || snap.Status != SubscriptionStatusActive || !snap.Target.Before(snap.ExpiresAt) {
		return errors.New("invalid refund subscription snapshot")
	}
	if !p.matchesRefundTerm(sub.StartsAt) {
		// The provider already refunded the old purchase. Its term has no
		// remaining time to deduct from the replacement subscription.
		p.SubDaysToDeduct = 0
		return nil
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	until := sub.ExpiresAt
	if until.After(snap.ExpiresAt) {
		until = snap.ExpiresAt
	}
	duration := min(snap.ExpiresAt.Sub(snap.Target), until.Sub(now))
	if duration < 0 {
		duration = 0
	}
	p.SubDaysToDeduct = int(duration / (24 * time.Hour))
	target := sub.ExpiresAt.Add(-duration)
	p.subscription = &refundSubscriptionTerm{StartsAt: sub.StartsAt, ExpiresAt: sub.ExpiresAt, Status: sub.Status, Target: target}
	if duration == 0 {
		return nil
	}
	repo := s.subscriptionSvc.userSubRepo
	if err := repo.ExtendExpiry(ctx, sub.ID, target); err != nil {
		return fmt.Errorf("deduct subscription term: %w", err)
	}
	if !target.After(now) && sub.Status == SubscriptionStatusActive {
		return repo.UpdateStatus(ctx, sub.ID, SubscriptionStatusExpired)
	}
	return nil
}

func (s *PaymentService) correctLegacyRefundTerm(ctx context.Context, p *RefundPlan) error {
	term := refundTermDuration(p.Order, p.RefundAmount)
	if term <= 0 || p.SubDaysToDeduct <= 0 || p.SubDaysToDeduct > MaxValidityDays {
		return errors.New("invalid legacy refund term")
	}
	if term >= time.Duration(p.SubDaysToDeduct)*24*time.Hour {
		return nil
	}
	if err := s.returnLegacySubscriptionHold(ctx, p); err != nil {
		return err
	}
	p.deductionHeld = false
	if err := s.snapshotRefundSubscription(ctx, p); err != nil {
		if errors.Is(err, ErrSubscriptionExpired) {
			p.SubDaysToDeduct = 0
			return nil
		}
		return err
	}
	return s.settleRefundSubscription(ctx, p)
}

// Older pending refunds already shortened the subscription. Reverse the
// adjustment against the stored expiry, not "today + purchased days".
func (s *PaymentService) returnLegacySubscriptionHold(ctx context.Context, p *RefundPlan) error {
	if p.Order == nil || p.Order.SubscriptionDays == nil || p.Order.SubscriptionGroupID == nil ||
		p.SubDaysToDeduct <= 0 || p.SubDaysToDeduct > min(*p.Order.SubscriptionDays, MaxValidityDays) {
		return errors.New("cannot verify legacy subscription hold")
	}
	sub, err := s.lockRefundSubscription(ctx, p)
	if errors.Is(err, ErrSubscriptionNotFound) || dbent.IsNotFound(err) {
		return restoreRevokedRefundTerm(ctx, p)
	}
	if err != nil {
		return fmt.Errorf("cannot verify legacy subscription hold: %w", err)
	}
	if !p.matchesRefundTerm(sub.StartsAt) {
		return errors.New("cannot return a legacy hold to a replacement subscription")
	}
	expires := sub.ExpiresAt.AddDate(0, 0, p.SubDaysToDeduct)
	if expires.After(MaxExpiresAt) {
		return errors.New("legacy subscription restoration would exceed maximum expiry")
	}
	repo := s.subscriptionSvc.userSubRepo
	if err := repo.ExtendExpiry(ctx, sub.ID, expires); err != nil {
		return err
	}
	if sub.Status == SubscriptionStatusExpired && expires.After(time.Now()) {
		return repo.UpdateStatus(ctx, sub.ID, SubscriptionStatusActive)
	}
	return nil
}

// The old revoke-on-exhaustion path soft-deleted the original row without
// changing its expiry. Restore that row only when the pending audit and
// deletion agree; a later administrative revocation must remain in force.
func restoreRevokedRefundTerm(ctx context.Context, p *RefundPlan) error {
	tx := dbent.TxFromContext(ctx)
	if tx == nil || p.legacyHeldAt.IsZero() || p.SubscriptionID <= 0 {
		return errors.New("missing evidence for legacy subscription restoration")
	}
	q := tx.UserSubscription.Query().Where(usersubscription.IDEQ(p.SubscriptionID),
		usersubscription.UserIDEQ(p.Order.UserID), usersubscription.GroupIDEQ(*p.Order.SubscriptionGroupID),
		usersubscription.StatusEQ(SubscriptionStatusActive), usersubscription.DeletedAtNotNil())
	if paymentAuditDialect(tx.Client()) != dialect.SQLite {
		q.ForUpdate()
	}
	includeDeleted := mixins.SkipSoftDelete(ctx)
	row, err := q.Only(includeDeleted)
	if err != nil {
		return fmt.Errorf("verify revoked subscription: %w", err)
	}
	deleted := *row.DeletedAt
	if !p.matchesRefundTerm(row.StartsAt) || deleted.After(p.legacyHeldAt) || p.legacyHeldAt.Sub(deleted) > 5*time.Minute ||
		row.ExpiresAt.After(deleted.AddDate(0, 0, p.SubDaysToDeduct)) {
		return errors.New("revocation does not match refund; verify manually")
	}
	exists, err := tx.UserSubscription.Query().Where(usersubscription.UserIDEQ(row.UserID),
		usersubscription.GroupIDEQ(row.GroupID), usersubscription.DeletedAtIsNil()).Exist(ctx)
	if err != nil {
		return err
	}
	if exists {
		return ErrSubscriptionRestoreConflict
	}
	update := tx.UserSubscription.UpdateOneID(row.ID).ClearDeletedAt()
	if !row.ExpiresAt.After(time.Now()) {
		update.SetStatus(SubscriptionStatusExpired)
	}
	return update.Exec(includeDeleted)
}

func (s *PaymentService) invalidateRefundDeduction(ctx context.Context, p *RefundPlan) {
	switch p.DeductionType {
	case payment.DeductionTypeBalance:
		if p.BalanceToDeduct > 0 {
			s.invalidateRefundBalanceCache(ctx, p.Order.UserID)
		}
	case payment.DeductionTypeSubscription:
		if s.subscriptionSvc != nil && p.Order.SubscriptionGroupID != nil {
			if err := s.subscriptionSvc.invalidateSubscriptionCaches(p.Order.UserID, *p.Order.SubscriptionGroupID); err != nil {
				slog.Warn("invalidate refund subscription cache", "orderID", p.OrderID, "error", err)
			}
		}
	}
}
