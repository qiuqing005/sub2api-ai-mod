package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strconv"
	"strings"
	"time"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/ent/paymentorder"
	"github.com/Wei-Shaw/sub2api/ent/paymentproviderinstance"
	"github.com/Wei-Shaw/sub2api/internal/payment"
	"github.com/Wei-Shaw/sub2api/internal/payment/provider"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/servertiming"
)

// --- Refund Flow ---

var createPaymentProviderFromInstance = provider.CreateProvider

const (
	refundProviderTimeout = time.Minute
	refundSettleTimeout   = 15 * time.Second
)

// getOrderProviderInstance looks up the provider instance that processed this order.
// For legacy orders without provider_instance_id, it resolves only when the
// historical instance is uniquely identifiable from the stored order fields.
func (s *PaymentService) getOrderProviderInstance(ctx context.Context, o *dbent.PaymentOrder) (*dbent.PaymentProviderInstance, error) {
	if s == nil || s.entClient == nil || o == nil {
		return nil, nil
	}

	if snapshot := psOrderProviderSnapshot(o); snapshot != nil {
		return s.resolveSnapshotOrderProviderInstance(ctx, o, snapshot)
	}

	instIDStr := strings.TrimSpace(psStringValue(o.ProviderInstanceID))
	if instIDStr == "" {
		return s.resolveUniqueLegacyOrderProviderInstance(ctx, o)
	}

	instID, err := strconv.ParseInt(instIDStr, 10, 64)
	if err != nil {
		return nil, nil
	}
	return s.entClient.PaymentProviderInstance.Get(ctx, instID)
}

// getRefundOrderProviderInstance resolves the provider instance for refund paths.
// Refunds must be pinned to an explicit historical binding, so legacy
// "best-effort" provider guessing is intentionally not allowed here.
func (s *PaymentService) getRefundOrderProviderInstance(ctx context.Context, o *dbent.PaymentOrder) (*dbent.PaymentProviderInstance, error) {
	if s == nil || s.entClient == nil || o == nil {
		return nil, nil
	}

	if snapshot := psOrderProviderSnapshot(o); snapshot != nil {
		return s.resolveSnapshotOrderProviderInstance(ctx, o, snapshot)
	}

	instIDStr := strings.TrimSpace(psStringValue(o.ProviderInstanceID))
	if instIDStr == "" {
		return nil, nil
	}

	instID, err := strconv.ParseInt(instIDStr, 10, 64)
	if err != nil {
		return nil, fmt.Errorf("order %d refund provider instance id is invalid: %s", o.ID, instIDStr)
	}
	inst, err := s.entClient.PaymentProviderInstance.Get(ctx, instID)
	if err != nil {
		if dbent.IsNotFound(err) {
			return nil, fmt.Errorf("order %d refund provider instance %s is missing", o.ID, instIDStr)
		}
		return nil, err
	}
	return inst, nil
}

func (s *PaymentService) resolveUniqueLegacyOrderProviderInstance(ctx context.Context, o *dbent.PaymentOrder) (*dbent.PaymentProviderInstance, error) {
	paymentType := payment.GetBasePaymentType(strings.TrimSpace(o.PaymentType))
	providerKey := strings.TrimSpace(psStringValue(o.ProviderKey))
	if providerKey != "" {
		instances, err := s.entClient.PaymentProviderInstance.Query().
			Where(paymentproviderinstance.ProviderKeyEQ(providerKey)).
			All(ctx)
		if err != nil {
			return nil, err
		}
		matched := psFilterLegacyOrderProviderInstances(paymentType, instances)
		if len(matched) == 1 {
			return matched[0], nil
		}
		return nil, nil
	}

	if paymentType == "" {
		return nil, nil
	}

	instances, err := s.entClient.PaymentProviderInstance.Query().
		All(ctx)
	if err != nil {
		return nil, err
	}

	matched := psFilterLegacyOrderProviderInstances(paymentType, instances)
	if len(matched) == 1 {
		return matched[0], nil
	}
	return nil, nil
}

func psFilterLegacyOrderProviderInstances(orderPaymentType string, instances []*dbent.PaymentProviderInstance) []*dbent.PaymentProviderInstance {
	if len(instances) == 0 {
		return nil
	}
	if strings.TrimSpace(orderPaymentType) == "" {
		return instances
	}
	var matched []*dbent.PaymentProviderInstance
	for _, inst := range instances {
		if psLegacyOrderMatchesInstance(orderPaymentType, inst) {
			matched = append(matched, inst)
		}
	}
	return matched
}

func psLegacyOrderMatchesInstance(orderPaymentType string, inst *dbent.PaymentProviderInstance) bool {
	if inst == nil {
		return false
	}

	baseType := payment.GetBasePaymentType(strings.TrimSpace(orderPaymentType))
	instanceProviderKey := strings.TrimSpace(inst.ProviderKey)
	if baseType == "" {
		return false
	}

	if baseType == payment.TypeStripe {
		return instanceProviderKey == payment.TypeStripe
	}
	if instanceProviderKey == payment.TypeStripe {
		return false
	}
	if instanceProviderKey == baseType {
		return true
	}
	return payment.InstanceSupportsType(inst.SupportedTypes, baseType)
}

func (s *PaymentService) RequestRefund(ctx context.Context, oid, uid int64, reason string) error {
	o, err := s.validateRefundRequest(ctx, oid, uid)
	if err != nil {
		return err
	}
	u, err := s.userRepo.GetByID(ctx, o.UserID)
	if err != nil {
		return fmt.Errorf("get user: %w", err)
	}
	if u.Balance < o.Amount {
		return infraerrors.BadRequest("BALANCE_NOT_ENOUGH", "refund amount exceeds balance")
	}
	nr := strings.TrimSpace(reason)
	now := time.Now()
	by := fmt.Sprintf("%d", uid)
	c, err := s.entClient.PaymentOrder.Update().Where(paymentorder.IDEQ(oid), paymentorder.UserIDEQ(uid), paymentorder.StatusEQ(OrderStatusCompleted), paymentorder.OrderTypeEQ(payment.OrderTypeBalance)).SetStatus(OrderStatusRefundRequested).SetRefundRequestedAt(now).SetRefundRequestReason(nr).SetRefundRequestedBy(by).SetRefundAmount(o.Amount).Save(ctx)
	if err != nil {
		return fmt.Errorf("update: %w", err)
	}
	if c == 0 {
		return infraerrors.Conflict("CONFLICT", "order status changed")
	}
	s.writeAuditLog(ctx, oid, "REFUND_REQUESTED", fmt.Sprintf("user:%d", uid), map[string]any{"amount": o.Amount, "reason": nr})
	return nil
}

func (s *PaymentService) validateRefundRequest(ctx context.Context, oid, uid int64) (*dbent.PaymentOrder, error) {
	o, err := s.entClient.PaymentOrder.Get(ctx, oid)
	if err != nil {
		return nil, infraerrors.NotFound("NOT_FOUND", "order not found")
	}
	if o.UserID != uid {
		return nil, infraerrors.Forbidden("FORBIDDEN", "no permission")
	}
	if o.OrderType != payment.OrderTypeBalance {
		return nil, infraerrors.BadRequest("INVALID_ORDER_TYPE", "only balance orders can request refund")
	}
	if o.Status != OrderStatusCompleted {
		return nil, infraerrors.BadRequest("INVALID_STATUS", "only completed orders can request refund")
	}
	// Check provider instance allows user refund
	inst, err := s.getRefundOrderProviderInstance(ctx, o)
	if err != nil || inst == nil {
		return nil, infraerrors.Forbidden("USER_REFUND_DISABLED", "refund is not available for this order")
	}
	if !inst.AllowUserRefund {
		return nil, infraerrors.Forbidden("USER_REFUND_DISABLED", "user refund is not enabled for this provider")
	}
	return o, nil
}

func (s *PaymentService) PrepareRefund(ctx context.Context, oid int64, amt float64, reason string, force, deduct bool) (*RefundPlan, *RefundResult, error) {
	o, err := s.entClient.PaymentOrder.Get(ctx, oid)
	if err != nil {
		return nil, nil, infraerrors.NotFound("NOT_FOUND", "order not found")
	}
	// REFUND_PENDING 只能通过 QueryAndFinalizeRefund 收敛：重新发起会重复扣减并向网关重复退款。
	ok := []string{OrderStatusCompleted, OrderStatusRefundRequested, OrderStatusRefundFailed}
	if !psSliceContains(ok, o.Status) {
		return nil, nil, infraerrors.BadRequest("INVALID_STATUS", "order status does not allow refund")
	}
	// Check provider instance allows admin refund
	inst, instErr := s.getRefundOrderProviderInstance(ctx, o)
	if instErr != nil {
		slog.Warn("refund: provider instance lookup failed", "orderID", oid, "error", instErr)
		return nil, nil, infraerrors.InternalServer("PROVIDER_LOOKUP_FAILED", "failed to look up payment provider for this order")
	}
	if inst == nil {
		// Legacy order without provider_instance_id — block refund
		return nil, nil, infraerrors.Forbidden("REFUND_DISABLED", "refund is not available for this order")
	}
	if !inst.RefundEnabled {
		return nil, nil, infraerrors.Forbidden("REFUND_DISABLED", "refund is not enabled for this provider")
	}
	if amt == 0 {
		amt = o.Amount
	}
	if !validRefundAmount(amt) {
		return nil, nil, infraerrors.BadRequest("INVALID_AMOUNT", "refund amount must be positive with at most two decimal places")
	}
	if amt > o.Amount {
		return nil, nil, infraerrors.BadRequest("REFUND_AMOUNT_EXCEEDED", "refund amount exceeds recharge")
	}
	ga := calculateGatewayRefundAmount(o.Amount, o.PayAmount, amt, PaymentOrderCurrency(o))
	if ga <= 0 {
		return nil, nil, infraerrors.BadRequest("INVALID_AMOUNT", "refund amount cannot be represented in the payment currency")
	}
	rr := strings.TrimSpace(reason)
	if rr == "" && o.RefundRequestReason != nil {
		rr = *o.RefundRequestReason
	}
	if rr == "" {
		rr = fmt.Sprintf("refund order:%d", o.ID)
	}
	p := &RefundPlan{OrderID: oid, Order: o, RefundAmount: amt, GatewayAmount: ga, Reason: rr, Force: force, DeductBalance: deduct, DeductionType: payment.DeductionTypeNone}
	if o.Status == OrderStatusRefundFailed {
		held, err := s.outstandingRefundHold(ctx, o)
		if err != nil {
			return nil, nil, err
		}
		if held != nil {
			if !deduct || held.RefundAmount != amt {
				return nil, nil, infraerrors.Conflict("REFUND_HOLD_EXISTS", "return the outstanding deduction before changing the refund")
			}
			held.applyTo(p)
			p.refundID = ""
			return p, nil, nil
		}
	}
	if deduct {
		if er := s.prepDeduct(ctx, o, p, force); er != nil {
			return nil, er, nil
		}
	}
	return p, nil, nil
}

func (s *PaymentService) prepDeduct(ctx context.Context, o *dbent.PaymentOrder, p *RefundPlan, force bool) *RefundResult {
	if o.OrderType == payment.OrderTypeSubscription {
		term := refundTermDuration(o, p.RefundAmount)
		if o.SubscriptionGroupID != nil && term > 0 && s.subscriptionSvc != nil {
			sub, err := s.subscriptionSvc.GetActiveSubscription(ctx, o.UserID, *o.SubscriptionGroupID)
			if err == nil && sub != nil {
				p.DeductionType = payment.DeductionTypeSubscription
				p.SubDaysToDeduct = int(term / (24 * time.Hour))
				p.SubscriptionID = sub.ID
				return nil
			}
		}
		if !force {
			return &RefundResult{Success: false, Warning: "cannot find active subscription for deduction, use force", RequireForce: true}
		}
		p.DeductionType = payment.DeductionTypeNone
		return nil
	}
	u, err := s.userRepo.GetByID(ctx, o.UserID)
	if err != nil {
		if !force {
			return &RefundResult{Success: false, Warning: "cannot fetch user balance, use force", RequireForce: true}
		}
		return nil
	}
	p.DeductionType = payment.DeductionTypeBalance
	if u.Balance < p.RefundAmount && !force {
		return &RefundResult{Success: false, Warning: "user balance is insufficient for deduction, use force", RequireForce: true}
	}
	p.BalanceToDeduct = math.Max(0, math.Min(p.RefundAmount, u.Balance))
	return nil
}

type availableBalanceDeductor interface {
	DeductAvailableBalance(ctx context.Context, id int64, amount float64) (float64, error)
}

func (s *PaymentService) deductAvailableBalance(ctx context.Context, userID int64, amount float64) (float64, error) {
	repo, ok := s.userRepo.(availableBalanceDeductor)
	if !ok {
		return 0, errors.New("user repository does not support available balance deduction")
	}
	return repo.DeductAvailableBalance(ctx, userID, amount)
}

// invalidateRefundBalanceCache 退款扣减或归还余额后失效计费缓存，否则网关在缓存 TTL 内仍按旧余额放行。
func (s *PaymentService) invalidateRefundBalanceCache(ctx context.Context, userID int64) {
	if s.redeemService == nil {
		return
	}
	s.redeemService.invalidateRedeemCaches(ctx, userID, &RedeemCode{Type: RedeemTypeBalance})
}

func (s *PaymentService) ExecuteRefund(ctx context.Context, p *RefundPlan) (*RefundResult, error) {
	providerCtx, stop := context.WithTimeout(ctx, refundProviderTimeout)
	defer stop()
	if err := s.beginRefund(providerCtx, p); err != nil {
		return nil, err
	}
	resp, err := s.gwRefund(providerCtx, p)
	// The client may disconnect while the payment provider is responding.
	settleCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), refundSettleTimeout)
	defer cancel()
	if err != nil {
		p.refundID = refundResponseID(resp)
		return s.recordRefundOutcome(settleCtx, p, err)
	}
	return s.finishRefund(settleCtx, p, resp)
}

func (s *PaymentService) gwRefund(ctx context.Context, p *RefundPlan) (*payment.RefundResponse, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if p.Order.PaymentTradeNo == "" {
		s.writeAuditLog(ctx, p.Order.ID, "REFUND_NO_TRADE_NO", "admin", map[string]any{"detail": "skipped"})
		return &payment.RefundResponse{Status: payment.ProviderStatusSuccess}, nil
	}

	// Use the exact provider instance that created this order, not a random one
	// from the registry. Each instance has its own merchant credentials.
	prov, err := s.getRefundProvider(ctx, p.Order)
	if err != nil {
		return nil, fmt.Errorf("get refund provider: %w", err)
	}
	if err := validateProviderSnapshotMetadata(p.Order, prov.ProviderKey(), providerMerchantIdentityMetadata(prov)); err != nil {
		s.writeAuditLog(ctx, p.Order.ID, "REFUND_PROVIDER_METADATA_MISMATCH", "admin", map[string]any{
			"detail": err.Error(),
		})
		return nil, err
	}
	finishProviderCall := servertiming.ObserveDependency(ctx, "payment")
	resp, err := prov.Refund(ctx, payment.RefundRequest{
		TradeNo: p.Order.PaymentTradeNo,
		OrderID: p.Order.OutTradeNo,
		Amount:  formatGatewayRefundAmount(p.GatewayAmount, p.Order),
		Reason:  p.Reason,
	})
	finishProviderCall()
	if resp != nil && (validateRefundProviderResponse(resp) == nil || strings.TrimSpace(resp.Status) == payment.ProviderStatusFailed) {
		return resp, nil
	}
	if errors.Is(err, payment.ErrRefundNotSubmitted) || errors.Is(err, payment.ErrRefundRejected) {
		return nil, err
	}
	// EasyPay exposes an explicit business rejection as an error without a
	// response. Transport errors, empty bodies and unknown states are ambiguous.
	if err != nil && prov.ProviderKey() == payment.TypeEasyPay && strings.HasPrefix(err.Error(), "easypay refund failed (HTTP ") {
		return nil, err
	}
	return &payment.RefundResponse{Status: payment.ProviderStatusPending, RefundID: refundResponseID(resp)}, nil
}

func formatGatewayRefundAmount(amount float64, order *dbent.PaymentOrder) string {
	return payment.FormatAmountForCurrency(amount, PaymentOrderCurrency(order))
}

func validateRefundProviderResponse(resp *payment.RefundResponse) error {
	if resp == nil {
		return fmt.Errorf("payment refund response missing")
	}
	status := strings.TrimSpace(resp.Status)
	switch status {
	case payment.ProviderStatusSuccess, payment.ProviderStatusRefunded, payment.ProviderStatusPending:
		return nil
	case payment.ProviderStatusFailed:
		return fmt.Errorf("payment refund failed: status %s", status)
	default:
		return fmt.Errorf("payment refund returned unknown status: %s", status)
	}
}

func (s *PaymentService) finishRefund(ctx context.Context, p *RefundPlan, resp *payment.RefundResponse) (*RefundResult, error) {
	p.refundID = refundResponseID(resp)
	if p.subscription == nil {
		p.deductionHeld = true
	}
	if resp != nil && strings.TrimSpace(resp.Status) == payment.ProviderStatusFailed {
		return s.recordRefundOutcome(ctx, p, validateRefundProviderResponse(resp))
	}
	if validateRefundProviderResponse(resp) != nil || strings.TrimSpace(resp.Status) == payment.ProviderStatusPending {
		return s.markRefundPending(ctx, p)
	}
	return s.recordRefundOutcome(ctx, p, nil)
}

func (s *PaymentService) QueryAndFinalizeRefund(ctx context.Context, oid int64) (*RefundResult, error) {
	return s.queryAndFinalizeRefund(ctx, oid, false)
}

func (s *PaymentService) queryAndFinalizeRefund(ctx context.Context, oid int64, automatic bool) (*RefundResult, error) {
	o, err := s.entClient.PaymentOrder.Get(ctx, oid)
	if err != nil {
		return nil, infraerrors.NotFound("NOT_FOUND", "order not found")
	}
	if o.Status == OrderStatusRefundFailed {
		return s.retryRefundReturn(ctx, o, automatic)
	}
	if o.Status != OrderStatusRefundPending && o.Status != OrderStatusRefunding {
		return nil, infraerrors.BadRequest("INVALID_STATUS", "order has no unresolved refund")
	}
	entry, err := latestRefundEvent(ctx, s.entClient, oid, "REFUNDING", "REFUND_PENDING",
		"REFUND_CONFIRMED", "REFUND_DECLINED", "REFUND_NOT_SUBMITTED", "REFUND_FAILED", "REFUND_GATEWAY_FAILED")
	if err != nil {
		return nil, err
	}
	action := ""
	if entry != nil {
		action, _, _ = strings.Cut(entry.Action, ":")
		if action == "REFUND_FAILED" || action == "REFUND_GATEWAY_FAILED" {
			entry = nil
		}
	}
	d, err := parseRefundDetail(entry)
	if err != nil {
		return nil, err
	}
	if automatic && !d.canAutoReconcile(o, action) {
		return nil, nil
	}
	if d.RefundAmount != 0 && (!validRefundAmount(d.RefundAmount) || d.RefundAmount > o.Amount ||
		o.RefundAmount > 0 && d.RefundAmount != o.RefundAmount) {
		return nil, infraerrors.Conflict("REFUND_RECONCILIATION_REQUIRED", "inconsistent refund amount; verify manually")
	}
	// An in-flight call can still succeed after a query returns "not found".
	// Only a journalled dispatch is leased; old REFUNDING orders have no lease.
	if action == "REFUNDING" && time.Since(d.requestedAt) < refundProviderTimeout+refundSettleTimeout {
		return nil, infraerrors.Conflict("REFUND_IN_PROGRESS", "refund request is still in progress")
	}
	plan := s.refundFinalizePlan(o)
	legacyUnknown := entry == nil
	switch {
	case legacyUnknown:
		// Rows without an atomic hold journal: do not infer a
		// debit, credit or full refund from the purchase price.
		plan.DeductionType = payment.DeductionTypeNone
		plan.BalanceToDeduct = 0
	case d.DeductionHeld || d.Subscription != nil || d.DeductionType == payment.DeductionTypeNone:
		d.applyTo(plan)
	case !d.DeductionRollbackOK:
		plan.DeductionType = payment.DeductionTypeNone
		plan.BalanceToDeduct = 0
	case o.OrderType == payment.OrderTypeSubscription:
		plan.legacyHeldAt = d.LegacyHeldAt
		if plan.legacyHeldAt.IsZero() {
			plan.legacyHeldAt = d.requestedAt
		}
		if early := s.prepDeduct(ctx, o, plan, false); early != nil {
			return nil, errors.New("cannot verify legacy subscription deduction")
		}
	}
	if d.RefundAmount > 0 {
		plan.RefundAmount = d.RefundAmount
		plan.GatewayAmount = calculateGatewayRefundAmount(o.Amount, o.PayAmount, d.RefundAmount, PaymentOrderCurrency(o))
	}
	// Preserve the amount actually sent, but never replay an old full gateway
	// refund as a partial ledger debit (or vice versa).
	if plan.RefundAmount > 0 && plan.GatewayAmount <= 0 {
		return nil, infraerrors.Conflict("REFUND_RECONCILIATION_REQUIRED", "unrepresentable refund amount; verify manually")
	}
	if d.GatewayAmount > 0 {
		full := calculateGatewayRefundAmount(o.Amount, o.PayAmount, o.Amount, PaymentOrderCurrency(o))
		if d.GatewayAmount > full || (d.GatewayAmount == full) != (plan.RefundAmount == o.Amount) {
			return nil, infraerrors.Conflict("REFUND_RECONCILIATION_REQUIRED", "gateway and order disagree on full refund; verify manually")
		}
		plan.GatewayAmount = d.GatewayAmount
	}
	plan.refundID = d.RefundID
	plan.dispatchedAt = d.DispatchedAt
	switch action {
	case "REFUND_CONFIRMED":
		return s.finalizePendingRefundSuccess(ctx, plan)
	case "REFUND_DECLINED":
		return s.finalizeRefundFailed(ctx, plan, errors.New("provider declined refund"))
	case "REFUND_NOT_SUBMITTED":
		return s.finalizeRefundFailed(ctx, plan, payment.ErrRefundNotSubmitted)
	}

	prov, err := s.getRefundProvider(ctx, o)
	if err != nil {
		return nil, fmt.Errorf("get refund provider: %w", err)
	}
	if err := validateProviderSnapshotMetadata(o, prov.ProviderKey(), providerMerchantIdentityMetadata(prov)); err != nil {
		return nil, err
	}
	queryProvider, ok := prov.(payment.RefundQueryProvider)
	if !ok {
		return nil, infraerrors.BadRequest("REFUND_QUERY_UNSUPPORTED", "this payment provider does not support refund status query; please verify manually")
	}
	req := payment.RefundQueryRequest{
		TradeNo: o.PaymentTradeNo, OrderID: o.OutTradeNo, RefundID: d.RefundID, RequestedAt: d.requestedAt,
	}
	if prov.ProviderKey() == payment.TypeStripe && req.RefundID == "" && !d.DispatchedAt.IsZero() {
		req.RequestedAt = d.DispatchedAt
	}
	if plan.GatewayAmount > 0 {
		req.Amount = formatGatewayRefundAmount(plan.GatewayAmount, o)
		// Match the deterministic out_request_no used by Alipay. WeChat
		// reconstructs its own request number from the same gateway amount.
		if req.RefundID == "" && prov.ProviderKey() == payment.TypeAlipay {
			req.RefundID = o.OutTradeNo + "-refund-" + strings.ReplaceAll(req.Amount, ".", "")
		}
	}
	finishProviderCall := servertiming.ObserveDependency(ctx, "payment")
	resp, err := queryProvider.QueryRefund(ctx, req)
	finishProviderCall()
	if err != nil && (resp == nil || (strings.TrimSpace(resp.Status) != payment.ProviderStatusSuccess &&
		strings.TrimSpace(resp.Status) != payment.ProviderStatusRefunded)) {
		return nil, fmt.Errorf("query refund: %w", err)
	}
	if resp == nil {
		return nil, errors.New("payment refund query response missing")
	}
	settleCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), refundSettleTimeout)
	defer cancel()
	if id := refundResponseID(resp); id != "" {
		if (automatic || d.GatewayAmount > 0) && d.RefundID != "" && id != d.RefundID {
			return nil, infraerrors.Conflict("REFUND_ID_MISMATCH", "refund query returned a different refund")
		}
		plan.refundID = id
	}
	status := strings.TrimSpace(resp.Status)
	if plan.RefundAmount <= 0 || plan.RefundAmount > o.Amount || legacyUnknown && status == payment.ProviderStatusFailed {
		return nil, infraerrors.Conflict("REFUND_RECONCILIATION_REQUIRED",
			"legacy refund status: "+status+"; verify refund amount and previous deduction manually")
	}
	plan.restoreStatus = ""
	switch status {
	case payment.ProviderStatusSuccess, payment.ProviderStatusRefunded:
		return s.recordRefundOutcome(settleCtx, plan, nil)
	case payment.ProviderStatusFailed:
		return s.recordRefundOutcome(settleCtx, plan, validateRefundProviderResponse(resp))
	case payment.ProviderStatusPending:
		if !legacyUnknown && (o.Status == OrderStatusRefunding || d.RefundID == "" && plan.refundID != "") {
			return s.markRefundPending(settleCtx, plan)
		}
		return &RefundResult{Success: false, Warning: "gateway refund is still pending confirmation"}, nil
	default:
		return nil, validateRefundProviderResponse(resp)
	}
}

func (s *PaymentService) finalizePendingRefundSuccess(ctx context.Context, p *RefundPlan) (*RefundResult, error) {
	if p.Order.Status != OrderStatusRefundPending && p.Order.Status != OrderStatusRefunding {
		return nil, infraerrors.Conflict("CONFLICT", "order status changed")
	}
	status := OrderStatusRefunded
	if p.RefundAmount != p.Order.Amount {
		status = OrderStatusPartiallyRefunded
	}
	err := s.refundTx(ctx, p, status, func(ctx context.Context, client *dbent.Client, next *RefundPlan) error {
		if err := s.applyRefundFinalDeduction(ctx, next); err != nil {
			return err
		}
		if err := client.PaymentOrder.UpdateOneID(next.OrderID).
			SetRefundAmount(next.RefundAmount).SetRefundReason(next.Reason).SetRefundAt(time.Now()).
			SetForceRefund(next.Force).ClearFailedAt().ClearFailedReason().Exec(ctx); err != nil {
			return fmt.Errorf("mark refund: %w", err)
		}
		return createPaymentAuditLogTx(ctx, client, next.OrderID, "REFUND_SUCCESS", next.auditDetail())
	})
	if err != nil {
		return nil, err
	}
	if !p.deductionHeld {
		s.invalidateRefundDeduction(ctx, p)
	}
	return &RefundResult{Success: true, BalanceDeducted: p.BalanceToDeduct, SubDaysDeducted: p.SubDaysToDeduct}, nil
}

func (s *PaymentService) refundFinalizePlan(o *dbent.PaymentOrder) *RefundPlan {
	refundAmount := o.RefundAmount
	reason := strings.TrimSpace(psStringValue(o.RefundReason))
	if reason == "" {
		reason = fmt.Sprintf("refund order:%d", o.ID)
	}
	return &RefundPlan{
		OrderID:       o.ID,
		Order:         o,
		RefundAmount:  refundAmount,
		GatewayAmount: calculateGatewayRefundAmount(o.Amount, o.PayAmount, refundAmount, PaymentOrderCurrency(o)),
		Reason:        reason,
		Force:         o.ForceRefund,
		DeductBalance: true,
		DeductionType: payment.DeductionTypeBalance,
		BalanceToDeduct: func() float64 {
			if o.OrderType == payment.OrderTypeBalance {
				return refundAmount
			}
			return 0
		}(),
	}
}

func (s *PaymentService) applyRefundFinalDeduction(ctx context.Context, p *RefundPlan) error {
	if p.deductionHeld {
		// A legacy partial refund may have held all purchased days. Correct
		// only the excess in the same transaction as the success receipt.
		if p.DeductionType == payment.DeductionTypeSubscription {
			return s.correctLegacyRefundTerm(ctx, p)
		}
		return nil
	}
	if p.DeductionType == payment.DeductionTypeBalance && p.BalanceToDeduct > 0 {
		deducted, err := s.deductAvailableBalance(ctx, p.Order.UserID, p.BalanceToDeduct)
		if err != nil {
			return fmt.Errorf("deduction: %w", err)
		}
		p.BalanceToDeduct = deducted
	}
	if p.DeductionType == payment.DeductionTypeSubscription {
		if p.subscription == nil {
			if err := s.snapshotRefundSubscription(ctx, p); err != nil {
				return err
			}
		}
		return s.settleRefundSubscription(ctx, p)
	}
	return nil
}

func (s *PaymentService) finalizeRefundFailed(ctx context.Context, p *RefundPlan, gErr error) (*RefundResult, error) {
	if p.Order.Status != OrderStatusRefundPending && p.Order.Status != OrderStatusRefunding {
		return nil, infraerrors.Conflict("CONFLICT", "order status changed")
	}
	warning := "gateway refund failed: " + psErrMsg(gErr)
	status, action := OrderStatusRefundFailed, "REFUND_FAILED"
	if p.restoreStatus == OrderStatusCompleted || p.restoreStatus == OrderStatusRefundRequested {
		status, action = p.restoreStatus, "REFUND_GATEWAY_FAILED"
	}
	var returnErr error
	err := s.refundTx(ctx, p, status, func(ctx context.Context, client *dbent.Client, next *RefundPlan) error {
		if next.deductionHeld && next.DeductionType != payment.DeductionTypeNone {
			returnErr = s.returnHeldRefundDeduction(ctx, next)
			if returnErr != nil {
				return returnErr
			}
			if err := createPaymentAuditLogTx(ctx, client, next.OrderID, "REFUND_RETURNED", next.auditDetail()); err != nil {
				return err
			}
		}
		update := client.PaymentOrder.UpdateOneID(next.OrderID)
		switch status {
		case OrderStatusCompleted:
			update.SetRefundAmount(0).ClearRefundReason().SetForceRefund(false)
		case OrderStatusRefundRequested:
			update.SetRefundAmount(next.Order.Amount).ClearRefundReason().SetForceRefund(false)
		default:
			update.SetFailedAt(time.Now()).SetFailedReason(psErrMsg(gErr))
		}
		if err := update.Exec(ctx); err != nil {
			return err
		}
		return createPaymentAuditLogTx(ctx, client, next.OrderID, action, map[string]any{"detail": psErrMsg(gErr)})
	})
	if returnErr != nil {
		// The failed transaction left the hold intact. Record its full identity
		// so a local-only return or an explicit retry can consume it once.
		err = s.refundTx(ctx, p, OrderStatusRefundFailed, func(ctx context.Context, client *dbent.Client, next *RefundPlan) error {
			if err := client.PaymentOrder.UpdateOneID(next.OrderID).SetFailedAt(time.Now()).SetFailedReason(psErrMsg(gErr)).Exec(ctx); err != nil {
				return err
			}
			if err := createPaymentAuditLogTx(ctx, client, next.OrderID, "REFUND_ROLLBACK_FAILED", next.auditDetail()); err != nil {
				return err
			}
			return createPaymentAuditLogTx(ctx, client, next.OrderID, "REFUND_FAILED", map[string]any{
				"detail": psErrMsg(gErr), "rollbackError": psErrMsg(returnErr),
			})
		})
		warning += "; refund deduction rollback failed"
	} else if err == nil && p.deductionHeld {
		s.invalidateRefundDeduction(ctx, p)
	}
	if err != nil {
		return nil, err
	}
	return &RefundResult{Success: false, Warning: warning}, nil
}

func (s *PaymentService) retryRefundReturn(ctx context.Context, o *dbent.PaymentOrder, automatic bool) (*RefundResult, error) {
	held, err := s.outstandingRefundHold(ctx, o)
	if err != nil {
		return nil, err
	}
	if automatic && (held == nil || !held.canAutoReconcile(o, "REFUND_ROLLBACK_FAILED")) {
		return nil, nil
	}
	if held == nil {
		return nil, infraerrors.BadRequest("INVALID_STATUS", "failed refund has no outstanding deduction")
	}
	p := s.refundFinalizePlan(o)
	held.applyTo(p)
	err = s.refundTx(ctx, p, OrderStatusRefundFailed, func(ctx context.Context, client *dbent.Client, next *RefundPlan) error {
		if err := s.returnHeldRefundDeduction(ctx, next); err != nil {
			return err
		}
		return createPaymentAuditLogTx(ctx, client, next.OrderID, "REFUND_RETURNED", next.auditDetail())
	})
	if err != nil {
		return nil, err
	}
	s.invalidateRefundDeduction(ctx, p)
	return &RefundResult{Warning: "gateway refund failed; outstanding deduction returned"}, nil
}

// returnHeldRefundDeduction 归还进入 REFUND_PENDING 时保留的扣减；ctx 携带事务时随事务提交或回滚。
func (s *PaymentService) returnHeldRefundDeduction(ctx context.Context, p *RefundPlan) error {
	if p.DeductionType == payment.DeductionTypeBalance && p.BalanceToDeduct > 0 {
		// UpdateBalance counts positive deltas as new recharge. The transactional
		// balance repository can reverse the debit without changing that total.
		if tx := dbent.TxFromContext(ctx); tx != nil {
			if _, ok := s.userRepo.(RedeemUserAdjustmentRepository); ok {
				return tx.User.UpdateOneID(p.Order.UserID).AddBalance(p.BalanceToDeduct).Exec(ctx)
			}
		}
		if err := s.userRepo.UpdateBalance(ctx, p.Order.UserID, p.BalanceToDeduct); err != nil {
			return fmt.Errorf("return held balance deduction: %w", err)
		}
	}
	if p.DeductionType == payment.DeductionTypeSubscription && p.SubDaysToDeduct > 0 {
		return s.returnLegacySubscriptionHold(ctx, p)
	}
	return nil
}

// refundPendingAuditDetail 记录在 REFUND_PENDING 审计日志中。DeductionHeld 为 true 表示
// 进入 pending 时扣减被保留；旧记录没有该字段，扣减已在 pending 时归还（DeductionRollbackOK）。
type refundPendingAuditDetail struct {
	RefundID            string                  `json:"refundID"`
	DispatchedAt        time.Time               `json:"dispatchedAt,omitzero"`
	RefundAmount        float64                 `json:"refundAmount"`
	GatewayAmount       float64                 `json:"gatewayAmount,omitempty"`
	RestoreStatus       string                  `json:"restoreStatus,omitempty"`
	Reason              string                  `json:"reason"`
	Force               bool                    `json:"force"`
	DeductionRollbackOK bool                    `json:"deductionRollbackOK,omitempty"`
	DeductionHeld       bool                    `json:"deductionHeld,omitempty"`
	DeductionType       string                  `json:"deductionType,omitempty"`
	BalanceDeducted     float64                 `json:"balanceDeducted"`
	SubDaysDeducted     int                     `json:"subDaysDeducted"`
	SubscriptionID      int64                   `json:"subscriptionID,omitempty"`
	Subscription        *refundSubscriptionTerm `json:"subscription,omitempty"`
	LegacyHeldAt        time.Time               `json:"legacyHeldAt,omitzero"`
	// requestedAt 取自审计记录的创建时间，不参与序列化。
	requestedAt time.Time
}

func (d refundPendingAuditDetail) applyTo(p *RefundPlan) {
	p.deductionHeld = d.DeductionHeld
	p.subscription = d.Subscription
	p.restoreStatus = d.RestoreStatus
	p.refundID = d.RefundID
	p.DeductionType = d.DeductionType
	if p.DeductionType == "" {
		p.DeductionType = payment.DeductionTypeNone
	}
	p.BalanceToDeduct = d.BalanceDeducted
	p.SubDaysToDeduct = d.SubDaysDeducted
	p.SubscriptionID = d.SubscriptionID
	p.legacyHeldAt = d.LegacyHeldAt
	if p.DeductionType == payment.DeductionTypeSubscription && p.legacyHeldAt.IsZero() &&
		(p.subscription == nil || p.subscription.StartsAt.IsZero()) {
		p.legacyHeldAt = d.requestedAt
	}
}

// latestRefundPendingDetail 读取最近一次 REFUND_PENDING 审计。没有记录视为旧订单（扣减已在
// pending 时归还）；读取或解析失败必须返回错误：误判为旧记录会让保留的扣减被重复扣减或不再归还。
func (s *PaymentService) latestRefundPendingDetail(ctx context.Context, oid int64) (refundPendingAuditDetail, error) {
	logEntry, err := latestRefundEvent(ctx, s.entClient, oid, "REFUND_PENDING")
	if err != nil {
		return refundPendingAuditDetail{}, fmt.Errorf("load refund pending audit: %w", err)
	}
	return parseRefundDetail(logEntry)
}

// getRefundProvider creates a provider using the order's original instance config.
// Delegates to getOrderProvider which handles instance lookup and fallback.
func (s *PaymentService) getRefundProvider(ctx context.Context, o *dbent.PaymentOrder) (payment.Provider, error) {
	inst, err := s.getRefundOrderProviderInstance(ctx, o)
	if err != nil {
		return nil, err
	}
	if inst == nil {
		return nil, fmt.Errorf("refund provider instance is unavailable for order %d", o.ID)
	}
	return s.createProviderFromInstance(ctx, inst)
}

// Commit the receipt first: if local settlement fails, even providers with
// no query API can be reconciled without issuing another refund.
func (s *PaymentService) recordRefundOutcome(ctx context.Context, p *RefundPlan, gErr error) (*RefundResult, error) {
	action := "REFUND_CONFIRMED"
	if errors.Is(gErr, payment.ErrRefundNotSubmitted) {
		action = "REFUND_NOT_SUBMITTED"
	} else if gErr != nil {
		action = "REFUND_DECLINED"
	}
	err := s.refundTx(ctx, p, p.Order.Status, func(ctx context.Context, client *dbent.Client, next *RefundPlan) error {
		return createPaymentAuditLogTx(ctx, client, next.OrderID, action, next.auditDetail())
	})
	if err != nil {
		return nil, err
	}
	if gErr != nil {
		return s.finalizeRefundFailed(ctx, p, gErr)
	}
	return s.finalizePendingRefundSuccess(ctx, p)
}

// markRefundPending 在网关未给出终态时保留已执行的扣减：若此时归还，用户可在 pending 期间
// 消费这部分余额，终态成功时只能扣到剩余余额。网关确认失败后由 finalizeRefundFailed 归还。
// 订单状态与审计记录同事务写入，确保终态收敛时能读到保留的扣减。
func (s *PaymentService) markRefundPending(ctx context.Context, p *RefundPlan) (*RefundResult, error) {
	err := s.refundTx(ctx, p, OrderStatusRefundPending, func(ctx context.Context, client *dbent.Client, next *RefundPlan) error {
		next.restoreStatus = ""
		return saveRefundCheckpoint(ctx, client, next, "REFUND_PENDING")
	})
	if err != nil {
		return nil, err
	}
	return &RefundResult{Success: false, Warning: "gateway refund is pending confirmation"}, nil
}

func refundResponseID(resp *payment.RefundResponse) string {
	if resp == nil {
		return ""
	}
	return strings.TrimSpace(resp.RefundID)
}
