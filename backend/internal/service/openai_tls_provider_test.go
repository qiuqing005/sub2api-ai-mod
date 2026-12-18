package service

import (
	"context"
	"net/http"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/model"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/stretchr/testify/require"
)

type accountTLSLookupRepo struct {
	TLSFingerprintProfileRepository
	profile *model.TLSFingerprintProfile
	reads   int
}

func (r *accountTLSLookupRepo) GetByID(_ context.Context, id int64) (*model.TLSFingerprintProfile, error) {
	r.reads++
	if r.profile.ID == id {
		return r.profile, nil
	}
	return nil, nil
}

func TestProvideOpenAIGatewayServiceOwnedTLSProfile(t *testing.T) {
	owner := int64(12)
	stored := &model.TLSFingerprintProfile{ID: 8, OwnerAccountID: &owner, Name: "owned-account-12",
		CipherSuites: []uint16{0x1301, 0x1302, 0x1303}, ALPNProtocols: []string{"http/1.1"}}
	repo := &accountTLSLookupRepo{profile: stored}
	profiles := &TLSFingerprintProfileService{repo: repo}
	// Use the production provider and an initially cold cache: templates may be
	// assigned after process startup, while the request must preserve their identity.
	svc := ProvideOpenAIGatewayService(nil, nil, nil, nil, nil, nil, nil, nil,
		nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, profiles, nil)
	account := &Account{ID: owner, Platform: PlatformOpenAI, Type: AccountTypeOAuth,
		Extra: map[string]any{"enable_tls_fingerprint": true, "tls_fingerprint_profile_id": float64(8)}}
	profile := svc.resolveTLSProfile(account)
	require.NotNil(t, profile)
	require.NoError(t, tlsfingerprint.ConfigureHTTP1Transport(&http.Transport{}, profile, nil))
	require.Equal(t, stored.ToTLSProfile(), profile)
	require.Equal(t, profile, svc.resolveTLSProfile(account))
	require.Equal(t, 1, repo.reads, "warm requests should not query the database")

	t.Run("disabled", func(t *testing.T) {
		disabled := &Account{ID: owner, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
		require.Nil(t, svc.resolveTLSProfile(disabled))
	})
	t.Run("wrong owner remains rejected", func(t *testing.T) {
		other := *account
		other.ID++
		require.ErrorContains(t, tlsfingerprint.ConfigureHTTP1Transport(&http.Transport{}, svc.resolveTLSProfile(&other), nil), "belongs to another account")
	})
	t.Run("missing template remains rejected", func(t *testing.T) {
		missing := *account
		missing.Extra = map[string]any{"enable_tls_fingerprint": true, "tls_fingerprint_profile_id": 999}
		require.ErrorContains(t, tlsfingerprint.ConfigureHTTP1Transport(&http.Transport{}, svc.resolveTLSProfile(&missing), nil), "assigned account TLS profile is unavailable")
	})
}
