//go:build unit

package service

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/browserid"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
	"github.com/stretchr/testify/require"
)

type nativeUpstreamProbe struct {
	standard, tls, browser int
	req                    *http.Request
	err                    error
	profile                *tlsfingerprint.Profile
}

func (p *nativeUpstreamProbe) response(r *http.Request) (*http.Response, error) {
	p.req = r
	if p.err != nil {
		return nil, p.err
	}
	return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("ok"))}, nil
}

func (p *nativeUpstreamProbe) Do(r *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	p.standard++
	return p.response(r)
}
func (p *nativeUpstreamProbe) DoWithTLS(r *http.Request, _ string, _ int64, _ int, profile *tlsfingerprint.Profile) (*http.Response, error) {
	p.tls++
	p.profile = profile
	return p.response(r)
}
func (p *nativeUpstreamProbe) BrowserHeaderTimeout(*http.Request) time.Duration {
	return 47 * time.Second
}
func (p *nativeUpstreamProbe) DoWithBrowser(r *http.Request, id int64) (*http.Response, error) {
	p.browser++
	return p.response(r)
}

func TestNativeBrowserGrokForwardAndProbe(t *testing.T) {
	ctx := t.Context()
	identity, store := newBrowserTestService(t)
	a := &Account{ID: 91, Platform: PlatformGrok, Type: AccountTypeOAuth, Credentials: map[string]any{"sub": "local", "access_token": "fixture"},
		Extra: map[string]any{"browser_id_mode": "auto", "browser_id_lang": "ja-JP", "enable_tls_fingerprint": true}}
	require.NoError(t, NormalizeBrowserIdentityRecord(ctx, nil, a))
	store.accounts[a.ID] = cloneBrowserTestAccount(a)
	upstream := &nativeUpstreamProbe{}
	gateway := &OpenAIGatewayService{browserIdentity: identity, httpUpstream: upstream}
	probe := &AccountTestService{browserIdentity: identity, httpUpstream: upstream}
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://local.invalid/v1/responses", nil)
	require.NoError(t, err)
	r.Header.Set("Authorization", "Bearer fixture")
	r.Header.Set("User-Agent", "native-agent")
	r.Header.Set("Accept", "text/event-stream")
	resp, err := gateway.doOpenAIUpstream(r, "", a)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, 1, identity.Stats().Leases)
	lease := browserid.Operation(upstream.req.Context())
	require.NotNil(t, lease)
	require.Equal(t, a.ID, lease.Identity.AccountID)
	require.Equal(t, 47*time.Second, lease.Client.GetTransport().ResponseHeaderTimeout)
	require.Nil(t, lease.Client.GetClient().Jar)
	require.Zero(t, lease.Client.GetClient().Timeout)
	require.Equal(t, "Bearer fixture", upstream.req.Header.Get("Authorization"))
	require.Equal(t, "native-agent", upstream.req.UserAgent())
	require.Equal(t, "text/event-stream", upstream.req.Header.Get("Accept"))
	require.Contains(t, upstream.req.Header.Get("Accept-Language"), "ja-JP")
	require.Empty(t, r.Header.Get("Accept-Language"))
	require.NoError(t, resp.Body.Close())
	require.NoError(t, resp.Body.Close())
	require.Zero(t, identity.Stats().Leases)

	resp, err = probe.doGrokTestRequest(r, a)
	require.NoError(t, err)
	require.Same(t, lease.Client, browserid.Operation(upstream.req.Context()).Client)
	require.NoError(t, resp.Body.Close())
	upstream.err = context.Canceled
	_, err = probe.doUpstreamModelsRequest(r, "", a)
	require.ErrorIs(t, err, context.Canceled)
	require.Zero(t, identity.Stats().Leases)
	require.Equal(t, 3, upstream.browser)
	upstream.err = nil
	other := browserid.WithOperation(ctx, &browserid.Lease{Identity: browserid.Identity{AccountID: 92}})
	_, err = probe.doGrokTestRequest(r.WithContext(other), a)
	require.ErrorIs(t, err, browserid.ErrRetiredIdentity)
	stale := cloneBrowserTestAccount(a)
	stale.Credentials["sub"] = "different"
	_, err = probe.doGrokTestRequest(r, stale)
	require.ErrorIs(t, err, browserid.ErrRetiredIdentity)
	proxyID := int64(72)
	stale = cloneBrowserTestAccount(a)
	stale.ProxyID = &proxyID
	_, err = probe.doGrokTestRequest(r, stale)
	require.ErrorContains(t, err, "configured proxy")
	require.Equal(t, 3, upstream.browser)
	require.Zero(t, upstream.standard)
	search := &GatewayService{browserIdentity: identity, httpUpstream: upstream}
	result, err := search.DoGrokNativeResponsesJSON(ctx, a, []byte(`{"tools":[{"type":"web_search"}]}`))
	require.NoError(t, err)
	require.Equal(t, "ok", string(result))
	require.Equal(t, 4, upstream.browser)
	require.Same(t, lease.Client, browserid.Operation(upstream.req.Context()).Client)
	require.Zero(t, identity.Stats().Leases)

	require.NoError(t, identity.SetEnabled(ctx, false))
	resp, err = gateway.doOpenAIUpstream(r, "", a)
	require.NoError(t, err)
	require.Equal(t, 1, upstream.tls)
	require.Equal(t, a.ID, upstream.profile.AccountID)
	require.NoError(t, resp.Body.Close())
	a.Type = AccountTypeAPIKey
	resp, err = gateway.doOpenAIUpstream(r, "", a)
	require.NoError(t, err)
	require.Equal(t, 1, upstream.standard)
	require.NoError(t, resp.Body.Close())
	require.Zero(t, identity.Stats().Leases)
}

type grokRefreshTransportProbe struct {
	GrokOAuthClient
	check func(context.Context)
}

func (p grokRefreshTransportProbe) RefreshToken(ctx context.Context, _, _, _ string) (*xai.TokenResponse, error) {
	p.check(ctx)
	return &xai.TokenResponse{AccessToken: "fixture", ExpiresIn: 3600}, nil
}

func TestNativeBrowserGrokRefreshSwitches(t *testing.T) {
	identity, store := newBrowserTestService(t)
	ctx := t.Context()
	a := &Account{ID: 42, Platform: PlatformGrok, Type: AccountTypeOAuth,
		Credentials: map[string]any{"sub": "local", "refresh_token": "fixture"},
		Extra:       map[string]any{"browser_id_mode": "auto", "browser_id_lang": "zh-CN", "enable_tls_fingerprint": true}}
	require.NoError(t, NormalizeBrowserIdentityRecord(ctx, nil, a))
	store.accounts[a.ID] = a
	var modes []string
	oauth := NewGrokOAuthService(nil, grokRefreshTransportProbe{check: func(ctx context.Context) {
		client, lang, err := browserid.OAuthOperationClient(ctx)
		require.NoError(t, err)
		switch {
		case browserid.Operation(ctx) != nil:
			require.NotNil(t, client)
			require.Contains(t, lang, "zh-CN")
			require.Empty(t, client.Headers)
			modes = append(modes, "browser")
		case client != nil:
			require.Empty(t, lang)
			require.NotNil(t, client.GetTransport().TLSHandshakeContext)
			modes = append(modes, "tls")
		default:
			modes = append(modes, "standard")
		}
	}})
	defer oauth.Stop()
	oauth.browserIdentity = identity
	for _, step := range []string{"browser", "tls", "standard"} {
		if step == "tls" {
			a.Extra["browser_id_mode"] = "off"
		} else if step == "standard" {
			a.Extra["enable_tls_fingerprint"] = false
		}
		_, err := oauth.RefreshAccountToken(ctx, a)
		require.NoError(t, err)
		require.Zero(t, identity.Stats().Leases)
	}
	require.Equal(t, []string{"browser", "tls", "standard"}, modes)
	_, err := identity.Prepare(ctx, "operator", BrowserPreauthInput{Platform: "not-a-provider", Mode: "auto"})
	require.Error(t, err)
	_, err = identity.ClaimAccount(ctx, "unused", "operator", &Account{Platform: PlatformGrok, Type: AccountTypeAPIKey}, nil)
	require.ErrorIs(t, err, ErrBrowserPreauthMismatch)
}

type grokSSOIdentityProbe struct {
	GrokOAuthClient
	seen []browserid.Identity
}

func (p *grokSSOIdentityProbe) ConvertSSOToBuild(ctx context.Context, _ string, _ string) (*xai.TokenResponse, error) {
	lease := browserid.Operation(ctx)
	if lease == nil {
		return nil, ErrBrowserPreauthMismatch
	}
	p.seen = append(p.seen, lease.Identity)
	return &xai.TokenResponse{AccessToken: "fixture-" + lease.Identity.PreAuthID, ExpiresIn: 3600}, nil
}

func TestNativeBrowserGrokSSOImportIsolatesRows(t *testing.T) {
	ctx := t.Context()
	identity, _ := newBrowserTestService(t)
	probe := &grokSSOIdentityProbe{}
	svc := NewGrokOAuthService(nil, probe)
	svc.browserIdentity = identity
	defer svc.Stop()
	extra := map[string]any{"browser_id_mode": "auto", "browser_id_lang": "ja-JP"}
	for i := range 2 {
		info, id, err := svc.ConvertSSOForImport(ctx, "fixture", "admin:1", nil, extra)
		require.NoError(t, err)
		require.NotEmpty(t, id)
		require.Equal(t, probe.seen[i].PreAuthID, id)
		require.Zero(t, identity.Stats().Leases)
		a := &Account{Platform: PlatformGrok, Type: AccountTypeOAuth, Credentials: svc.BuildAccountCredentials(info)}
		if i == 1 {
			_, err = identity.ClaimAccount(ctx, probe.seen[0].PreAuthID, "admin:1", a, nil)
			require.ErrorIs(t, err, ErrBrowserPreauthMismatch)
		}
		saved, err := identity.ClaimAccount(ctx, id, "admin:1", a, nil)
		require.NoError(t, err)
		require.Equal(t, "ja-JP", saved.GetExtraString("browser_id_lang"))
		require.Equal(t, probe.seen[i].Seed, saved.GetExtraString("browser_id_seed"))
		require.NotContains(t, saved.Credentials, "sso_token")
	}
	require.NotEqual(t, probe.seen[0].Seed, probe.seen[1].Seed)
}
