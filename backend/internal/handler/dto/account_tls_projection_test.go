package dto

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

func TestAccountTLSProjection(t *testing.T) {
	for _, tc := range []struct {
		name      string
		platform  string
		kind      string
		enabled   bool
		profileID int64
		want      bool
	}{
		{"antigravity_oauth", "antigravity", "oauth", true, 71, true},
		{"openai_oauth", "openai", "oauth", true, 72, true},
		{"openai_apikey", "openai", "apikey", true, 73, false},
		{"anthropic_oauth", "anthropic", "oauth", true, 74, true},
		{"anthropic_setup", "anthropic", "setup-token", true, 75, true},
		{"legacy_default_profile", "antigravity", "oauth", true, -1, true},
		{"disabled", "antigravity", "oauth", false, 0, false},
		{"unsupported_upstream", "antigravity", "upstream", true, 76, false},
		{"gemini_oauth", "gemini", "oauth", true, 77, true},
		{"grok_oauth", "grok", "oauth", true, 78, true},
		{"gemini_key", "gemini", "apikey", true, 79, false},
		{"openai_relay", "openai", "cpr", true, 80, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := &service.Account{
				ID: 1, Platform: tc.platform, Type: tc.kind,
				Extra: map[string]any{"enable_tls_fingerprint": tc.enabled,
					"tls_fingerprint_profile_id": tc.profileID, "unrelated": "keep"},
			}
			for name, value := range map[string]any{
				"detail":  AccountFromService(src),
				"shallow": AccountFromServiceShallow(src),
				"list":    AccountListItemFromAccount(AccountFromServiceShallow(src)),
			} {
				t.Run(name, func(t *testing.T) {
					raw, err := json.Marshal(value)
					require.NoError(t, err)
					var body map[string]any
					require.NoError(t, json.Unmarshal(raw, &body))
					if tc.want {
						require.Equal(t, true, body["enable_tls_fingerprint"])
						require.Equal(t, float64(tc.profileID), body["tls_fingerprint_profile_id"])
					} else {
						require.NotEqual(t, true, body["enable_tls_fingerprint"])
						require.Empty(t, body["tls_fingerprint_profile_id"])
					}
				})
			}
			require.Equal(t, tc.enabled, src.Extra["enable_tls_fingerprint"])
			require.Equal(t, tc.profileID, src.Extra["tls_fingerprint_profile_id"])
			require.Equal(t, "keep", src.Extra["unrelated"])
		})
	}
}
