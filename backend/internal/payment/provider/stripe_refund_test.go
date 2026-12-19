//go:build unit

package provider

import (
	"context"
	"encoding/json"
	"net/url"
	"strconv"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/payment"
	"github.com/stretchr/testify/require"
	stripe "github.com/stripe/stripe-go/v85"
)

type stripeRefundListBackend struct {
	stripeRefundBackend
	query url.Values
	items []*stripe.Refund
	more  bool
}

func (b *stripeRefundListBackend) CallRaw(_, _, _ string, body []byte, _ *stripe.Params, out stripe.LastResponseSetter) error {
	var err error
	b.query, err = url.ParseQuery(string(body))
	if err != nil {
		return err
	}
	data, err := json.Marshal(map[string]any{"data": b.items, "has_more": b.more})
	if err != nil {
		return err
	}
	return json.Unmarshal(data, out)
}

func TestStripeRefundQueryRequiresUniqueDispatchMatch(t *testing.T) {
	start := time.Now().UTC().Add(-time.Hour)
	req := payment.RefundQueryRequest{OrderID: "order", TradeNo: "pi_order", Amount: "9.99", RequestedAt: start}
	matching := &stripe.Refund{
		ID: "re_actual", Amount: 999, Currency: stripe.CurrencyCNY, Created: start.Unix() + 3,
		PaymentIntent: &stripe.PaymentIntent{ID: req.TradeNo}, Metadata: map[string]string{"orderId": req.OrderID},
		Status: stripe.RefundStatusSucceeded,
	}
	other := func(change func(*stripe.Refund)) *stripe.Refund {
		r := *matching
		r.ID = "re_other"
		change(&r)
		return &r
	}
	newer := other(func(r *stripe.Refund) { r.Created += 2; r.Amount = 1000 })
	for _, tc := range []struct {
		name string
		rows []*stripe.Refund
		more bool
		ok   bool
	}{
		{"not latest", []*stripe.Refund{newer, matching}, false, true},
		{"other amount", []*stripe.Refund{newer}, false, false},
		{"other currency", []*stripe.Refund{other(func(r *stripe.Refund) { r.Currency = stripe.CurrencyUSD })}, false, false},
		{"other intent", []*stripe.Refund{other(func(r *stripe.Refund) { r.PaymentIntent = &stripe.PaymentIntent{ID: "pi_else"} })}, false, false},
		{"missing intent", []*stripe.Refund{other(func(r *stripe.Refund) { r.PaymentIntent = nil })}, false, false},
		{"other order", []*stripe.Refund{other(func(r *stripe.Refund) { r.Metadata = map[string]string{"orderId": "else"} })}, false, false},
		{"unbound", []*stripe.Refund{other(func(r *stripe.Refund) { r.Metadata = nil })}, false, false},
		{"before attempt", []*stripe.Refund{other(func(r *stripe.Refund) { r.Created = start.Unix() - 1 })}, false, false},
		{"later attempt", []*stripe.Refund{other(func(r *stripe.Refund) { r.Created = start.Unix() + 61 })}, false, false},
		{"ambiguous", []*stripe.Refund{matching, other(func(r *stripe.Refund) { r.Status = stripe.RefundStatusFailed })}, false, false},
		{"truncated", []*stripe.Refund{matching}, true, false},
		{"none", nil, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			backend := &stripeRefundListBackend{items: tc.rows, more: tc.more}
			prov := &Stripe{initialized: true, config: map[string]string{"currency": "CNY"},
				sc: stripe.NewClient("sk_test", stripe.WithBackends(&stripe.Backends{API: backend}))}
			resp, err := prov.QueryRefund(context.Background(), req)
			require.Equal(t, req.TradeNo, backend.query.Get("payment_intent"))
			require.Equal(t, strconv.FormatInt(start.Unix(), 10), backend.query.Get("created[gte]"))
			require.Equal(t, strconv.FormatInt(start.Unix()+60, 10), backend.query.Get("created[lte]"))
			if tc.ok {
				require.NoError(t, err)
				require.Equal(t, matching.ID, resp.RefundID)
				require.Equal(t, payment.ProviderStatusSuccess, resp.Status)
			} else {
				require.Error(t, err)
				require.Nil(t, resp)
			}
		})
	}
}

func TestStripeRefundQueryWithoutTimeDoesNotList(t *testing.T) {
	backend := &stripeRefundListBackend{}
	prov := &Stripe{initialized: true, config: map[string]string{"currency": "CNY"},
		sc: stripe.NewClient("sk_test", stripe.WithBackends(&stripe.Backends{API: backend}))}
	_, err := prov.Refund(context.Background(), payment.RefundRequest{OrderID: "order", TradeNo: "pi_order", Amount: "9.99"})
	require.NoError(t, err)
	require.Equal(t, "order", backend.params[0].Metadata["orderId"])
	_, err = prov.QueryRefund(context.Background(), payment.RefundQueryRequest{OrderID: "order", TradeNo: "pi_order", Amount: "9.99"})
	require.Error(t, err)
	require.Nil(t, backend.query)
}
