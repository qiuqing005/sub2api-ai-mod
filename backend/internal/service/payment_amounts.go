package service

import (
	"math"

	"github.com/Wei-Shaw/sub2api/internal/payment"
	"github.com/shopspring/decimal"
)

const defaultBalanceRechargeMultiplier = 1.0

func normalizeBalanceRechargeMultiplier(multiplier float64) float64 {
	if math.IsNaN(multiplier) || math.IsInf(multiplier, 0) || multiplier <= 0 {
		return defaultBalanceRechargeMultiplier
	}
	return multiplier
}

// normalizeSubscriptionUSDToCNYRate 将非法值归一为 0（换算关闭）。
// 与余额倍率不同，0 是合法状态：表示订阅保持 price 直付的存量行为。
func normalizeSubscriptionUSDToCNYRate(rate float64) float64 {
	if math.IsNaN(rate) || math.IsInf(rate, 0) || rate < 0 {
		return 0
	}
	return rate
}

func calculateCreditedBalance(paymentAmount, multiplier float64) float64 {
	return decimal.NewFromFloat(paymentAmount).
		Mul(decimal.NewFromFloat(normalizeBalanceRechargeMultiplier(multiplier))).
		Round(2).
		InexactFloat64()
}

// payment_orders.refund_amount is decimal(20,2) even when the gateway
// accepts a different number of fractional digits.
func validRefundAmount(amount float64) bool {
	if amount <= 0 || math.IsNaN(amount) || math.IsInf(amount, 0) {
		return false
	}
	d := decimal.NewFromFloat(amount)
	return d.Equal(d.Truncate(2))
}

func calculateGatewayRefundAmount(orderAmount, payAmount, refundAmount float64, currency string) float64 {
	if orderAmount <= 0 || payAmount <= 0 || !validRefundAmount(refundAmount) {
		return 0
	}
	fractionDigits := int32(payment.CurrencyMaxFractionDigits(currency))
	order, refund := decimal.NewFromFloat(orderAmount), decimal.NewFromFloat(refundAmount)
	paid := decimal.NewFromFloat(payAmount)
	full := paid.Round(fractionDigits)
	// Provider reconciliation may be one minor unit over. Never round a
	// smaller, intentionally partial refund up to the entire order.
	if refund.GreaterThanOrEqual(order) {
		if paymentAmountExceedsByMoreThanTolerance(refundAmount, orderAmount, currency) {
			return 0
		}
		return full.InexactFloat64()
	}
	partial := paid.Mul(refund).DivRound(order, fractionDigits)
	if partial.GreaterThanOrEqual(full) {
		// This currency cannot represent the requested partial refund.
		return 0
	}
	return partial.InexactFloat64()
}
