//go:build unit

package service

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/browserid"
	"github.com/Wei-Shaw/sub2api/internal/pkg/geminicli"
	"github.com/imroc/req/v3"
	"github.com/stretchr/testify/require"
)

func TestGeminiOAuthPreauthExchange(t *testing.T) {
	t.Setenv(geminicli.GeminiCLIOAuthClientSecretEnv, "local-test-only")
	ctx := context.Background()
	identity, store := newBrowserTestService(t)
	proxy := &Proxy{ID: 9, Protocol: "http", Host: "proxy.invalid", Port: 3128}
	identity.proxies = &mockGeminiProxyRepo{getByIDFunc: func(context.Context, int64) (*Proxy, error) { return proxy, nil }}
	account := &Account{ID: 22, Platform: PlatformGemini, Type: AccountTypeOAuth, ProxyID: &proxy.ID,
		Extra: map[string]any{"browser_id_mode": "auto", "enable_tls_fingerprint": true}}
	require.NoError(t, NormalizeBrowserIdentityRecord(ctx, nil, account))
	store.accounts[account.ID] = account
	var err error
	identity.pool, err = browserid.NewPool(browserid.DefaultPoolLimits(), store, func(id browserid.Identity, opts browserid.Options, jar http.CookieJar) (*req.Client, error) {
		require.True(t, opts.NativeAPI)
		require.False(t, opts.ChatGPTCookies)
		require.Equal(t, proxy.URL(), opts.Proxy)
		require.NotNil(t, opts.TLSProfile)
		require.Equal(t, identity.profiles.ResolveTLSProfile(account).CacheKey(), opts.TLSProfile.CacheKey())
		return browserid.NewClient(id, opts, jar)
	})
	require.NoError(t, err)
	preauth, err := identity.Prepare(ctx, "operator", BrowserPreauthInput{
		Platform: PlatformGemini, Mode: "auto", Language: "en-US", TargetAccountID: account.ID, ProxyID: &proxy.ID,
	})
	require.NoError(t, err)
	begin := func() (context.Context, func()) {
		op, done, err := identity.BeginPreauth(ctx, preauth, "operator", PlatformGemini, &proxy.ID)
		require.NoError(t, err)
		return op, done
	}
	start, finish := begin()
	client := browserid.Operation(start).Client
	var calls []string
	check := func(op context.Context, proxyURL, stage string) {
		lease := browserid.Operation(op)
		require.NotNil(t, lease)
		require.Same(t, client, lease.Client)
		require.Equal(t, preauth, lease.Identity.PreAuthID)
		require.Equal(t, proxy.URL(), proxyURL)
		calls = append(calls, stage)
	}
	oauth := &mockGeminiOAuthClient{exchangeCodeFunc: func(op context.Context, provider, code, verifier, redirect, proxyURL string) (*geminicli.TokenResponse, error) {
		check(op, proxyURL, "exchange")
		require.Equal(t, "google_one", provider)
		require.Equal(t, "local-code", code)
		require.NotEmpty(t, verifier)
		require.Equal(t, geminicli.GeminiCLIRedirectURI, redirect)
		return &geminicli.TokenResponse{AccessToken: "local-access", RefreshToken: "local-refresh", ExpiresIn: 3600}, nil
	}}
	assist := &mockGeminiCodeAssistClient{loadCodeAssistFunc: func(op context.Context, token, proxyURL string, _ *geminicli.LoadCodeAssistRequest) (*geminicli.LoadCodeAssistResponse, error) {
		check(op, proxyURL, "project")
		require.Equal(t, "local-access", token)
		return &geminicli.LoadCodeAssistResponse{CloudAICompanionProject: "shared-project"}, nil
	}}
	drive := &mockDriveClient{getStorageQuotaFunc: func(op context.Context, token, proxyURL string) (*geminicli.DriveStorageInfo, error) {
		check(op, proxyURL, "drive")
		require.Equal(t, "local-access", token)
		return &geminicli.DriveStorageInfo{Limit: StorageTierAIPremium}, nil
	}}
	svc := ProvideGeminiOAuthService(identity.proxies, oauth, assist, drive, &config.Config{}, identity)
	defer svc.Stop()
	auth, err := svc.GenerateAuthURL(start, &proxy.ID, "", "", "google_one", "")
	finish()
	require.NoError(t, err)
	exchange, done := begin()
	defer done()
	input := &GeminiExchangeCodeInput{SessionID: auth.SessionID, ProxyID: &proxy.ID, Code: "local-code", State: "wrong"}
	_, err = svc.ExchangeCode(exchange, input)
	require.ErrorContains(t, err, "invalid state")
	require.Empty(t, calls)
	input.State = auth.State
	info, err := svc.ExchangeCode(exchange, input)
	require.NoError(t, err)
	require.Equal(t, []string{"exchange", "project", "drive"}, calls)
	require.Equal(t, GeminiTierGoogleAIPro, info.TierID)
	require.Equal(t, "shared-project", info.ProjectID)
	require.NoError(t, identity.RecordAuthorization(exchange, preauth, "operator", PlatformGemini, &proxy.ID, svc.BuildAccountCredentials(info)))
	_, err = svc.ExchangeCode(exchange, input)
	require.ErrorContains(t, err, "session not found")
}

func TestGeminiOAuthAccountRefreshPaths(t *testing.T) {
	ctx := context.Background()
	identity, store := newBrowserTestService(t)
	account := &Account{ID: 42, Platform: PlatformGemini, Type: AccountTypeOAuth, Status: StatusActive,
		Credentials: map[string]any{"oauth_type": "code_assist", "sub": "local-user", "refresh_token": "local-refresh", "expires_at": "1"},
		Extra:       map[string]any{"browser_id_mode": "auto", "enable_tls_fingerprint": true}}
	require.NoError(t, NormalizeBrowserIdentityRecord(ctx, nil, account))
	store.accounts[account.ID] = account
	repo := &refreshAPIAccountRepo{account: account}
	cfg := &config.Config{}
	cfg.Gemini.OAuth.ClientID, cfg.Gemini.OAuth.ClientSecret = "local-client", "local-secret"
	var client *req.Client
	var calls []string
	check := func(op context.Context, stage string) {
		lease := browserid.Operation(op)
		require.NotNil(t, lease)
		require.Equal(t, account.ID, lease.Identity.AccountID)
		require.Equal(t, 1, identity.Stats().Leases)
		require.Nil(t, lease.Client.GetClient().Jar)
		if client == nil {
			client = lease.Client
		}
		require.Same(t, client, lease.Client)
		calls = append(calls, stage)
	}
	oauth := &mockGeminiOAuthClient{refreshTokenFunc: func(op context.Context, provider, refresh, _ string) (*geminicli.TokenResponse, error) {
		check(op, provider)
		require.Equal(t, "local-refresh", refresh)
		if provider == "code_assist" {
			return nil, errors.New("unauthorized_client")
		}
		return &geminicli.TokenResponse{AccessToken: "refreshed", ExpiresIn: 3600}, nil
	}}
	assist := &mockGeminiCodeAssistClient{loadCodeAssistFunc: func(op context.Context, token, _ string, _ *geminicli.LoadCodeAssistRequest) (*geminicli.LoadCodeAssistResponse, error) {
		check(op, "project")
		require.Equal(t, "refreshed", token)
		return &geminicli.LoadCodeAssistResponse{CloudAICompanionProject: "local-project"}, nil
	}}
	drive := &mockDriveClient{getStorageQuotaFunc: func(op context.Context, token, _ string) (*geminicli.DriveStorageInfo, error) {
		check(op, "drive")
		require.Equal(t, "refreshed", token)
		return &geminicli.DriveStorageInfo{Limit: StorageTierAIPremium}, nil
	}}
	svc := ProvideGeminiOAuthService(nil, oauth, assist, drive, cfg, identity)
	defer svc.Stop()
	api := NewOAuthRefreshAPI(repo, nil)
	provider := ProvideGeminiTokenProvider(repo, nil, svc, api)
	got, err := provider.GetAccessToken(ctx, account)
	require.NoError(t, err)
	require.Equal(t, "refreshed", got)
	require.Equal(t, []string{"code_assist", "ai_studio", "project"}, calls)
	require.Zero(t, identity.Stats().Leases)
	require.Equal(t, "local-user", account.GetCredential("sub"))
	require.Equal(t, "local-refresh", account.GetCredential("refresh_token"))

	calls = nil
	account.Credentials["expires_at"] = "1"
	background := NewTokenRefreshService(repo, nil, nil, svc, nil, nil, nil, cfg, nil)
	defer background.Stop()
	background.SetRefreshAPI(api)
	for _, registration := range background.registrations {
		if registration.platform == PlatformGemini {
			require.NoError(t, background.refreshWithRetry(ctx, account, registration.refresher, registration.executor, time.Minute))
		}
	}
	require.Equal(t, []string{"code_assist", "ai_studio"}, calls)
	require.Equal(t, 2, repo.updateCredentialsCalls)
	require.Zero(t, identity.Stats().Leases)

	calls = nil
	delete(account.Credentials, "project_id")
	account.Credentials["auto_detect_project_id"] = "true"
	_, err = provider.GetAccessToken(ctx, account)
	require.NoError(t, err)
	require.Equal(t, "local-project", account.GetCredential("project_id"))
	require.Zero(t, identity.Stats().Leases)
	account.Credentials["oauth_type"] = "google_one"
	outer, release, err := identity.AcquireAccount(ctx, account)
	require.NoError(t, err)
	_, err = svc.RefreshAccountToken(outer, account)
	require.NoError(t, err)
	require.Equal(t, 1, identity.Stats().Leases)
	release()
	_, _, _, err = svc.RefreshAccountGoogleOneTier(ctx, account)
	require.NoError(t, err)
	require.Equal(t, []string{"project", "google_one", "drive", "drive"}, calls)
	require.Zero(t, identity.Stats().Leases)
}

func TestGeminiOAuthDisabledAndMismatchedRefresh(t *testing.T) {
	ctx := context.Background()
	identity, store := newBrowserTestService(t)
	account := &Account{ID: 8, Platform: PlatformGemini, Type: AccountTypeOAuth,
		Credentials: map[string]any{"oauth_type": "ai_studio", "refresh_token": "local-refresh"}}
	store.accounts[account.ID] = account
	calls := 0
	oauth := &mockGeminiOAuthClient{refreshTokenFunc: func(op context.Context, _, _, _ string) (*geminicli.TokenResponse, error) {
		require.Nil(t, browserid.Operation(op))
		calls++
		return &geminicli.TokenResponse{AccessToken: "refreshed", ExpiresIn: 3600}, nil
	}}
	svc := ProvideGeminiOAuthService(nil, oauth, nil, nil, &config.Config{}, identity)
	defer svc.Stop()
	_, err := svc.RefreshAccountToken(ctx, account)
	require.NoError(t, err)
	account.Extra = map[string]any{"browser_id_mode": "auto"}
	require.NoError(t, NormalizeBrowserIdentityRecord(ctx, nil, account))
	identity.settings.(*browserSettingsTest).enabled = "false"
	_, err = svc.RefreshAccountToken(ctx, account)
	require.NoError(t, err)
	identity.settings.(*browserSettingsTest).enabled = "true"
	other := browserid.WithOperation(ctx, &browserid.Lease{Identity: browserid.Identity{AccountID: 19}})
	_, err = svc.RefreshAccountToken(other, account)
	require.ErrorIs(t, err, browserid.ErrRetiredIdentity)
	account.Type = AccountTypeAPIKey
	_, err = svc.RefreshAccountToken(ctx, account)
	require.Error(t, err)
	require.Equal(t, 2, calls)
	require.Zero(t, identity.Stats().Active)
}

func TestGeminiOAuthTLSOnlyRefresh(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	identity, store := newBrowserTestService(t)
	proxy := &Proxy{ID: 7, Protocol: "socks5", Host: "proxy.invalid", Port: 1080}
	account := &Account{ID: 17, Platform: PlatformGemini, Type: AccountTypeOAuth, ProxyID: &proxy.ID,
		Credentials: map[string]any{"oauth_type": "ai_studio", "refresh_token": "local-refresh"},
		Extra:       map[string]any{"browser_id_mode": "off", "enable_tls_fingerprint": true}}
	store.accounts[account.ID] = account
	proxies := &mockGeminiProxyRepo{getByIDFunc: func(context.Context, int64) (*Proxy, error) { return proxy, nil }}
	calls := 0
	oauth := &mockGeminiOAuthClient{refreshTokenFunc: func(op context.Context, _, _, proxyURL string) (*geminicli.TokenResponse, error) {
		calls++
		require.Nil(t, browserid.Operation(op))
		require.Equal(t, proxy.URL(), proxyURL)
		client, lang, err := browserid.OAuthOperationClient(op)
		require.NoError(t, err)
		require.NotNil(t, client)
		require.Empty(t, lang)
		require.Empty(t, client.Headers)
		require.Nil(t, client.GetClient().Jar)
		transport := client.GetTransport()
		require.NotNil(t, transport.Proxy)
		bound, err := transport.Proxy(nil)
		require.NoError(t, err)
		require.Equal(t, "socks5h://proxy.invalid:1080", bound.String())

		// Exercise the configured handshake entirely in memory.
		cert, roots := newSMTPTestCert(t)
		client.GetTLSClientConfig().RootCAs = roots
		left, right := net.Pipe()
		defer left.Close()
		defer right.Close()
		var offered []uint16
		server := tls.Server(right, &tls.Config{
			Certificates: []tls.Certificate{cert},
			GetConfigForClient: func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
				offered = hello.CipherSuites
				return nil, nil
			},
		})
		done := make(chan error, 1)
		go func() { done <- server.HandshakeContext(op) }()
		require.NotNil(t, transport.TLSHandshakeContext)
		_, state, err := transport.TLSHandshakeContext(op, "localhost:443", left)
		require.NoError(t, err)
		require.NoError(t, <-done)
		require.True(t, state.HandshakeComplete)
		require.Equal(t, identity.profiles.ResolveTLSProfile(account).CipherSuites, offered)
		return &geminicli.TokenResponse{AccessToken: "refreshed", ExpiresIn: 3600}, nil
	}}
	svc := ProvideGeminiOAuthService(proxies, oauth, nil, nil, &config.Config{}, identity)
	defer svc.Stop()
	_, err := NewGeminiTokenRefresher(svc).Refresh(ctx, account)
	require.NoError(t, err)
	account.Extra["tls_fingerprint_profile_id"] = int64(999)
	_, err = svc.RefreshAccountToken(ctx, account)
	require.ErrorContains(t, err, "TLS profile")
	delete(account.Extra, "tls_fingerprint_profile_id")
	proxies.getByIDFunc = nil
	_, err = svc.RefreshAccountToken(ctx, account)
	require.ErrorContains(t, err, "configured proxy")
	require.Equal(t, 1, calls)
	require.Zero(t, identity.Stats().Active)
}
