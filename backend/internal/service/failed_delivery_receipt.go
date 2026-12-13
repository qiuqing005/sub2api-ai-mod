package service

import (
	"math"
	"strings"
	"unicode/utf8"

	"github.com/tiktoken-go/tokenizer"
)

// A receipt contains no request or response content. Its counters are written by
// the forwarding goroutine before it hands the result to the settlement worker.
type failedDeliveryReceipt struct {
	outputTokens int
	localTokens  int
}

// Keep only the unmetered suffix, in memory. Do not delay successful requests
// with tokenization. For oversized tails, count just the retained prefix.
const maxFailedDeliveryTail = 32 << 10

type deliveryTail struct {
	text strings.Builder
	full bool
}

func (d *deliveryTail) append(s string) {
	if d.full || s == "" {
		return
	}
	if remaining := maxFailedDeliveryTail - d.text.Len(); len(s) > remaining {
		for remaining > 0 && !utf8.RuneStart(s[remaining]) {
			remaining--
		}
		s = s[:remaining]
		d.full = true
	}
	d.text.WriteString(s)
}

func (d *deliveryTail) count(model string) int {
	return d.countPrefix(model, d.text.Len())
}

func (d *deliveryTail) countPrefix(model string, flushed int) int {
	if flushed <= 0 || flushed > d.text.Len() {
		return 0
	}
	// Do not charge a Gemini/Claude/unknown model using a guessed GPT encoding.
	codec, err := tokenizer.ForModel(tokenizer.Model(model))
	if err != nil {
		return 0
	}
	n, err := codec.Count(d.text.String()[:flushed])
	if err != nil {
		return 0
	}
	return n
}

func (r *ForwardResult) HasFailedDeliveryReceipt() bool {
	return r != nil && r.failedDelivery != nil
}

// Price only confirmed output, at the per-token price actually used for this
// request (including long-context tiers). Preserve raw cost for upstream quota.
// Do not prorate flat request fees or infer an input charge for a failed call.
func (r failedDeliveryReceipt) actualCost(cost *CostBreakdown, upstream ClaudeUsage) float64 {
	if cost == nil || cost.TotalCost <= 0 || cost.OutputCost <= 0 || cost.ActualCost <= 0 ||
		(cost.BillingMode != "" && cost.BillingMode != string(BillingModeToken)) ||
		r.outputTokens <= 0 || upstream.OutputTokens <= 0 || upstream.ImageOutputTokens != 0 {
		return 0
	}
	share := float64(min(r.outputTokens, upstream.OutputTokens)) / float64(upstream.OutputTokens)
	charge := cost.ActualCost * math.Min(1, cost.OutputCost/cost.TotalCost) * share
	if charge <= 0 || math.IsNaN(charge) || math.IsInf(charge, 0) {
		return 0
	}
	return charge
}
