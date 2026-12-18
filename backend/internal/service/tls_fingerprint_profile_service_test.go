package service

import (
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/model"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/stretchr/testify/require"
)

func TestTLSFingerprintProfileStableAccountAssignment(t *testing.T) {
	first := &TLSFingerprintProfileService{}
	first.setLocalCache([]*model.TLSFingerprintProfile{
		{ID: 2, Name: "two"}, {ID: 1, Name: "one"}, {ID: 3, Name: "three"},
	})
	restarted := &TLSFingerprintProfileService{}
	restarted.setLocalCache([]*model.TLSFingerprintProfile{
		{ID: 3, Name: "three"}, {ID: 1, Name: "one"}, {ID: 2, Name: "two"},
	})
	used := map[string]bool{}
	ja3, ja4 := map[string]bool{}, map[string]bool{}
	for id := int64(1); id <= 100; id++ {
		account := &Account{ID: id, Platform: PlatformOpenAI, Type: AccountTypeOAuth,
			Extra: map[string]any{"enable_tls_fingerprint": true, "tls_fingerprint_profile_id": -1}}
		profile := first.ResolveTLSProfile(account)
		used[profile.Name] = true
		fp, err := tlsfingerprint.Fingerprint(profile)
		require.NoError(t, err)
		require.False(t, ja3[fp.JA3Raw], "accounts must not share a JA3")
		require.False(t, ja4[fp.JA4Raw], "accounts must not share a JA4")
		ja3[fp.JA3Raw], ja4[fp.JA4Raw] = true, true
		for repeat := 0; repeat < 10; repeat++ {
			require.Equal(t, profile, first.ResolveTLSProfile(account))
			require.Equal(t, profile, restarted.ResolveTLSProfile(account))
		}
	}
	require.Len(t, used, 3)
}

func TestTLSFingerprintProfileExplicitDefaultAndDisabled(t *testing.T) {
	service := &TLSFingerprintProfileService{}
	service.setLocalCache([]*model.TLSFingerprintProfile{{ID: 7, Name: "chosen"}})
	account := &Account{Platform: PlatformOpenAI, Type: AccountTypeOAuth,
		Extra: map[string]any{"enable_tls_fingerprint": true, "tls_fingerprint_profile_id": 7}}
	require.Equal(t, "chosen", service.ResolveTLSProfile(account).Name)
	account.Extra["tls_fingerprint_profile_id"] = 0
	require.True(t, service.ResolveTLSProfile(account).UniquePerAccount)
	account.Extra["tls_fingerprint_profile_id"] = 999
	require.NotEmpty(t, service.ResolveTLSProfile(account).ValidationError)
	var missingService *TLSFingerprintProfileService
	require.NotEmpty(t, missingService.ResolveTLSProfile(account).ValidationError)
	account.Extra["enable_tls_fingerprint"] = false
	require.Nil(t, service.ResolveTLSProfile(account))
	require.Nil(t, service.ResolveTLSProfile(nil))
}

func TestTLSFingerprintOwnedProfileIsFrozen(t *testing.T) {
	owner := int64(15)
	stored := &model.TLSFingerprintProfile{ID: 9, OwnerAccountID: &owner, Name: "frozen", CipherSuites: []uint16{0x1302, 0x1301}, Extensions: []uint16{0, 43, 13}}
	s := &TLSFingerprintProfileService{}
	s.setLocalCache([]*model.TLSFingerprintProfile{stored})
	a := &Account{ID: owner, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Extra: map[string]any{"enable_tls_fingerprint": true, "tls_fingerprint_profile_id": 9}}
	require.Equal(t, stored.ToTLSProfile(), s.ResolveTLSProfile(a), "stored parameters cannot be regenerated from current defaults")
	a.ID++
	require.NotEmpty(t, s.ResolveTLSProfile(a).ValidationError)
	require.NotEqual(t, (&tlsfingerprint.Profile{}).CacheKey(), s.ResolveTLSProfile(a).CacheKey(), "an invalid binding cannot reuse a default transport")
}
