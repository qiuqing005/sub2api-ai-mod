package service

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAccountTLSFingerprintCanBeEnabledPerUpstreamAccount(t *testing.T) {
	for _, platform := range []string{PlatformOpenAI, PlatformAnthropic, PlatformAntigravity} {
		account := &Account{
			Platform: platform,
			Type:     AccountTypeOAuth,
			Extra: map[string]any{
				"enable_tls_fingerprint":     true,
				"tls_fingerprint_profile_id": float64(7),
			},
		}
		require.True(t, account.IsTLSFingerprintEnabled(), platform)
		require.Equal(t, int64(7), account.GetTLSFingerprintProfileID(), platform)
	}
}

func TestAccountTLSFingerprintRemainsDisabledForUnsupportedPlatform(t *testing.T) {
	for _, platform := range []string{PlatformGemini, PlatformGrok} {
		account := &Account{
			Platform: platform,
			Extra: map[string]any{
				"enable_tls_fingerprint":     true,
				"tls_fingerprint_profile_id": float64(7),
			},
		}
		require.False(t, account.IsTLSFingerprintEnabled(), platform)
	}
}

func TestAccountTLSFingerprintRandomProfileIDIsPreserved(t *testing.T) {
	account := &Account{
		Platform: PlatformOpenAI,
		Extra: map[string]any{
			"enable_tls_fingerprint":     true,
			"tls_fingerprint_profile_id": float64(-1),
		},
	}
	require.True(t, account.IsTLSFingerprintEnabled())
	require.Equal(t, int64(-1), account.GetTLSFingerprintProfileID())
}
