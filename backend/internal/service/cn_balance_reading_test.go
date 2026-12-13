//go:build unit

package service

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestKimiBalancePreservesLastReadingOnInvalidResponse(t *testing.T) {
	for _, tc := range []struct {
		name, wire string
		ok         bool
	}{
		{"zero", `{"code":0,"status":true,"data":{"available_balance":0}}`, true},
		{"numeric string", `{"data":{"available_balance":"0.0"}}`, true},
		{"absent", `{"data":{}}`, false},
		{"null", `{"data":{"available_balance":null}}`, false},
		{"invalid number", `{"data":{"available_balance":"NaN"}}`, false},
		{"provider error", `{"code":3,"data":{"available_balance":0}}`, false},
		{"failed status", `{"status":false,"data":{"available_balance":0}}`, false},
		{"error envelope", `{"error":{"message":"unavailable"},"data":{"available_balance":0}}`, false},
		{"truncated", `{"data":{"available_balance":0}`, false},
		{"oversized", `{"data":{"available_balance":0}}` + strings.Repeat(" ", cnBalanceMaxBodyBytes), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			field := cnExtraKey(PlatformKimi, cnBalanceExtraSuffixBalance)
			a := &Account{ID: 8, Platform: PlatformKimi, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "fixture", "account_mode": "payg"}, Extra: map[string]any{field: 25.0}}
			repo := &upstreamBillingProbeAccountRepo{accounts: map[int64]*Account{8: a}}
			transport := &httpUpstreamRecorder{resp: &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(tc.wire))}}
			s := NewCNProviderBalanceService(repo, nil, transport, nil)
			r, err := s.QueryBalanceForAccount(context.Background(), a)
			require.NoError(t, err)
			require.Equal(t, tc.ok, r.Success)
			require.Equal(t, tc.ok, r.Persisted)
			if tc.ok {
				require.Zero(t, a.Extra[field])
				require.Equal(t, "CNY", r.Currency)
			} else {
				require.NotEmpty(t, r.Error)
				require.Empty(t, r.Balances)
				require.Equal(t, 25.0, a.Extra[field])
				require.Empty(t, repo.updates)
			}
		})
	}
}
