//go:build unit

package provider

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/payment"
	"github.com/stretchr/testify/require"
)

func TestAirwallexRefundSubmissionOutcomes(t *testing.T) {
	for _, tc := range []struct {
		name      string
		authFails bool
		status    int
		body      string
		cause     error
	}{
		{"token failed", true, 401, `{"code":"credentials_invalid"}`, payment.ErrRefundNotSubmitted},
		{"validation", false, 400, `{"code":"invalid_amount"}`, payment.ErrRefundRejected},
		{"forbidden", false, 403, `{}`, payment.ErrRefundRejected},
		{"failed", false, 200, `{"status":"FAILED","id":"ref_1"}`, payment.ErrRefundRejected},
		{"conflict", false, 409, `{"code":"duplicate_request"}`, nil},
		{"unknown response", false, 200, `not-json`, nil},
		{"server error", false, 503, `{}`, nil},
		{"timeout", false, 408, `{}`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var submits atomic.Int32
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v1/authentication/login":
					if !tc.authFails {
						_, _ = w.Write([]byte(`{"token":"test","expires_at":"2099-01-01T00:00:00Z"}`))
						return
					}
				case "/api/v1/pa/refunds/create":
					submits.Add(1)
				default:
					t.Errorf("unexpected request: %s", r.URL.Path)
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()
			prov := mustTestAirwallexProvider(t, server)
			prov.config["clientId"] = t.Name()
			_, err := prov.Refund(context.Background(), payment.RefundRequest{TradeNo: "int_1", Amount: "9.99"})
			require.Error(t, err)
			if tc.authFails {
				require.Zero(t, submits.Load())
			} else {
				require.Equal(t, int32(1), submits.Load())
			}
			if tc.cause == nil {
				require.NotErrorIs(t, err, payment.ErrRefundNotSubmitted)
				require.NotErrorIs(t, err, payment.ErrRefundRejected)
			} else {
				require.ErrorIs(t, err, tc.cause)
			}
		})
	}
}
