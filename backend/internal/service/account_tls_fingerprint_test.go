package service

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAccountTLSFingerprintCanBeEnabledPerUpstreamAccount(t *testing.T) {
	for _, platform := range []string{PlatformOpenAI, PlatformAnthropic, PlatformAntigravity, PlatformGemini, PlatformGrok} {
		account := &Account{
			Platform: platform,
			Type:     AccountTypeOAuth,
			Extra: map[string]any{
				"enable_tls_fingerprint":     true,
				"tls_fingerprint_profile_id": float64(7),
			},
		}
		require.True(t, BrowserIdentityEligible(account), platform)
		require.True(t, account.IsTLSFingerprintEnabled(), platform)
		require.Equal(t, int64(7), account.GetTLSFingerprintProfileID(), platform)
	}
}

func TestAccountTLSFingerprintExcludesKeyBasedLogins(t *testing.T) {
	for _, kind := range []string{AccountTypeAPIKey, AccountTypeUpstream, AccountTypeCPR, AccountTypeBedrock, AccountTypeServiceAccount, "", "unknown"} {
		account := &Account{
			Platform: PlatformOpenAI, Type: kind,
			Extra: map[string]any{
				"enable_tls_fingerprint":     true,
				"tls_fingerprint_profile_id": float64(7),
			},
		}
		require.False(t, BrowserIdentityEligible(account), kind)
		require.False(t, account.IsTLSFingerprintEnabled(), kind)
		require.Nil(t, (*TLSFingerprintProfileService)(nil).ResolveTLSProfile(account))
		require.Equal(t, float64(7), account.Extra["tls_fingerprint_profile_id"])
	}
	parent := int64(13)
	setup := &Account{Platform: PlatformAnthropic, Type: AccountTypeSetupToken, Extra: map[string]any{"enable_tls_fingerprint": true}}
	require.True(t, setup.IsTLSFingerprintEnabled())
	setup.ParentAccountID = &parent
	require.False(t, BrowserIdentityEligible(setup))
	require.False(t, setup.IsTLSFingerprintEnabled())
}

func TestAccountTLSFingerprintRandomProfileIDIsPreserved(t *testing.T) {
	account := &Account{
		Platform: PlatformOpenAI, Type: AccountTypeOAuth,
		Extra: map[string]any{
			"enable_tls_fingerprint":     true,
			"tls_fingerprint_profile_id": float64(-1),
		},
	}
	require.True(t, account.IsTLSFingerprintEnabled())
	require.Equal(t, int64(-1), account.GetTLSFingerprintProfileID())
}
