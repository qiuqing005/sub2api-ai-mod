//go:build unit

package service

import (
	"bufio"
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/antigravity"
	"github.com/Wei-Shaw/sub2api/internal/pkg/browserid"
	"github.com/gin-gonic/gin"
	"github.com/imroc/req/v3"
	"github.com/stretchr/testify/require"
)

func TestAntigravityBrowserIdentityNativeLifecycle(t *testing.T) {
	ctx := context.Background()
	identity, store := newBrowserTestService(t)
	a := &Account{ID: 19, Platform: PlatformAntigravity, Type: AccountTypeOAuth,
		Credentials: map[string]any{"email": "local@example.invalid", "access_token": "local", "refresh_token": "local", "project_id": "local"},
		Extra:       map[string]any{"browser_id_mode": "auto", "enable_tls_fingerprint": true}}
	a.Credentials["model_mapping"] = map[string]any{"gemini-2.5-flash": "gemini-2.5-flash", "claude-sonnet-4-5": "claude-sonnet-4-5"}
	require.NoError(t, NormalizeBrowserIdentityRecord(ctx, nil, a))
	store.accounts[a.ID] = cloneBrowserTestAccount(a)
	var mu sync.Mutex
	paths := map[string]int{}
	streamDone := make(chan struct{})
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths[r.URL.Path]++
		mu.Unlock()
		if strings.HasPrefix(r.URL.Path, "/v1internal:") {
			if r.UserAgent() != antigravity.GetUserAgentForContext(r.Context()) {
				t.Errorf("native User-Agent changed: %q", r.UserAgent())
			}
		}
		for _, key := range []string{"Cookie", "Sec-Fetch-Mode", "Sec-Fetch-Site", "Sec-Ch-Ua"} {
			if r.Header.Get(key) != "" {
				t.Errorf("unexpected browser header %s", key)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "retrieveUserQuotaSummary"):
			io.WriteString(w, `{"groups":[{"displayName":"Gemini","buckets":[{"window":"weekly","remainingFraction":0.8}]}]}`)
		case strings.HasSuffix(r.URL.Path, "fetchAvailableModels"):
			io.WriteString(w, `{"models":{"gemini-3.8-flash":{"quotaInfo":{"remainingFraction":0.8}}}}`)
		case strings.HasSuffix(r.URL.Path, "loadCodeAssist"):
			io.WriteString(w, `{"cloudaicompanionProject":"local","currentTier":{"id":"free-tier"}}`)
		case strings.HasSuffix(r.URL.Path, "token"):
			io.WriteString(w, `{"access_token":"refreshed-local","expires_in":3600,"token_type":"Bearer"}`)
		case strings.HasSuffix(r.URL.Path, "streamGenerateContent"):
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, "data: {\"response\":{\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"hello\"}]}}]}}\n\n")
			w.(http.Flusher).Flush()
			select {
			case <-streamDone:
			case <-r.Context().Done():
				return
			}
			io.WriteString(w, "data: {\"response\":{\"candidates\":[{\"content\":{\"parts\":[{\"text\":\" world\"}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":2,\"candidatesTokenCount\":2}}}\n\n")
		default:
			io.WriteString(w, `{"userSettings":{}}`)
		}
	}))
	defer server.Close()
	target, err := url.Parse(server.URL)
	require.NoError(t, err)
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	identity.pool, err = browserid.NewPool(browserid.DefaultPoolLimits(), nil, func(id browserid.Identity, opts browserid.Options, jar http.CookieJar) (*req.Client, error) {
		c, err := browserid.NewClient(id, opts, jar)
		if err != nil {
			return nil, err
		}
		c.GetTLSClientConfig().RootCAs = roots
		c.GetTransport().WrapRoundTripFunc(func(rt http.RoundTripper) req.HttpRoundTripFunc {
			return func(r *http.Request) (*http.Response, error) {
				r = r.Clone(r.Context())
				r.URL.Scheme, r.URL.Host = target.Scheme, target.Host
				return rt.RoundTrip(r)
			}
		})
		return c, nil
	})
	require.NoError(t, err)
	factory := ProvideAntigravityClientFactory(nil, nil, identity)
	quota, err := NewAntigravityQuotaFetcher(nil, nil, factory).FetchQuota(ctx, a, "")
	require.NoError(t, err)
	require.NotNil(t, quota)
	require.Zero(t, identity.Stats().Leases)
	require.Equal(t, AntigravityPrivacySet, setAntigravityAccountPrivacy(ctx, "local", "local", "", a, factory))
	oauth := NewAntigravityOAuthService(nil, factory)
	defer oauth.Stop()
	refreshed, err := oauth.RefreshAccountToken(ctx, a)
	require.NoError(t, err)
	require.Equal(t, "refreshed-local", refreshed.AccessToken)
	require.Equal(t, "local@example.invalid", refreshed.Email)
	project, err := oauth.FillProjectID(ctx, a, "local")
	require.NoError(t, err)
	require.Equal(t, "local", project)
	require.Zero(t, identity.Stats().Leases)

	operation, release, err := identity.AcquireAccount(ctx, a)
	require.NoError(t, err)
	defer release()
	lease := browserid.Operation(operation)
	require.NotNil(t, lease)
	require.Zero(t, lease.Client.GetClient().Timeout)
	require.Nil(t, lease.CookieJar)
	request, err := antigravity.NewAPIRequestWithURL(operation, server.URL, "streamGenerateContent", "local", []byte(`{}`))
	require.NoError(t, err)
	svc := &AntigravityGatewayService{}
	resp, err := svc.doAntigravityRequest(nil, request, "", a)
	require.NoError(t, err)
	defer resp.Body.Close()
	line, err := bufio.NewReader(resp.Body).ReadString('\n')
	require.NoError(t, err)
	require.Contains(t, line, "hello", "first event must arrive before upstream finishes")
	require.Equal(t, 1, identity.Stats().Leases)
	close(streamDone)
	_, err = io.Copy(io.Discard, resp.Body)
	require.NoError(t, err)
	release()
	require.Zero(t, identity.Stats().Leases)
	require.Equal(t, 1, identity.Stats().Active, "refresh, quota and inference reuse one transport")
	svc.browserIdentity = identity
	svc.tokenProvider = &AntigravityTokenProvider{}
	svc.settingService = NewSettingService(&antigravitySettingRepoStub{}, &config.Config{Gateway: config.GatewayConfig{MaxLineSize: defaultMaxLineSize}})
	for _, claude := range []bool{false, true} {
		payload := []byte(`{"contents":[{"role":"user","parts":[{"text":"hello"}]}]}`)
		if claude {
			payload = []byte(`{"model":"claude-sonnet-4-5","max_tokens":100,"stream":true,"messages":[{"role":"user","content":"hello"}]}`)
		}
		recorder := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(recorder)
		c.Request = httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(payload))
		var forward *ForwardResult
		if claude {
			forward, err = svc.Forward(ctx, c, a, payload, false)
		} else {
			forward, err = svc.ForwardGemini(ctx, c, a, "gemini-2.5-flash", "streamGenerateContent", true, payload, false)
		}
		require.NoError(t, err)
		require.NotNil(t, forward)
		require.Contains(t, recorder.Body.String(), "hello")
		require.Zero(t, identity.Stats().Leases)
	}
	connection, err := svc.TestConnection(ctx, a, "gemini-2.5-flash")
	require.NoError(t, err)
	require.NotNil(t, connection)
	require.Zero(t, identity.Stats().Leases)
	mu.Lock()
	defer mu.Unlock()
	for _, path := range []string{"retrieveUserQuotaSummary", "fetchAvailableModels", "loadCodeAssist", "setUserSettings", "fetchUserInfo", "streamGenerateContent"} {
		require.Positive(t, paths["/v1internal:"+path], path)
	}
}

func TestAntigravityBrowserReauthPreservesTLS(t *testing.T) {
	ctx := context.Background()
	s, store := newBrowserTestService(t)
	a := &Account{ID: 15, Platform: PlatformAntigravity, Type: AccountTypeOAuth,
		Credentials: map[string]any{"email": "user@example.invalid"}, Extra: map[string]any{"browser_id_mode": "auto", "enable_tls_fingerprint": true}}
	require.NoError(t, NormalizeBrowserIdentityRecord(ctx, nil, a))
	store.accounts[a.ID] = a
	preauth, err := s.Prepare(ctx, "admin", BrowserPreauthInput{Platform: PlatformAntigravity, Mode: "auto", Language: "en-US", TargetAccountID: a.ID})
	require.NoError(t, err)
	var session browserPreauthSession
	require.NoError(t, json.Unmarshal([]byte(store.records[preauth]), &session))
	require.NotNil(t, session.TLSProfile)
	require.Equal(t, s.profiles.ResolveTLSProfile(a).CacheKey(), session.TLSProfile.CacheKey())
	operation, release, err := s.BeginPreauth(ctx, preauth, "admin", PlatformAntigravity, nil)
	require.NoError(t, err)
	defer release()
	require.Nil(t, browserid.Operation(operation).CookieJar)
}

func TestAntigravityBrowserSubjectRefreshAndIsolation(t *testing.T) {
	ctx := context.Background()
	s, store := newBrowserTestService(t)
	for _, id := range []int64{1, 2} {
		a := &Account{ID: id, Platform: PlatformAntigravity, Type: AccountTypeOAuth, Credentials: map[string]any{"email": "user@example.invalid"}, Extra: map[string]any{"browser_id_mode": "auto"}}
		require.NoError(t, NormalizeBrowserIdentityRecord(ctx, nil, a))
		store.accounts[id] = a
	}
	a := store.accounts[1]
	credentials, err := PreserveBrowserRefreshSubject(a, map[string]any{"access_token": "refreshed"})
	require.NoError(t, err)
	require.Equal(t, a.GetCredential("email"), credentials["email"])
	_, err = PreserveBrowserRefreshSubject(a, map[string]any{"email": "other@example.invalid"})
	require.Error(t, err)
	operation, release, err := s.AcquireAccount(ctx, a)
	require.NoError(t, err)
	defer release()
	_, _, err = s.AcquireAccount(operation, store.accounts[2])
	require.ErrorIs(t, err, browserid.ErrRetiredIdentity)
	other, done, err := s.AcquireAccount(ctx, store.accounts[2])
	require.NoError(t, err)
	defer done()
	require.NotSame(t, browserid.Operation(operation).Client, browserid.Operation(other).Client)

	preauth, err := s.Prepare(ctx, "admin", BrowserPreauthInput{Platform: PlatformAntigravity, Mode: "auto", Language: "en-US"})
	require.NoError(t, err)
	prectx, finish, err := s.BeginPreauth(ctx, preauth, "admin", PlatformAntigravity, nil)
	require.NoError(t, err)
	require.NotNil(t, browserid.Operation(prectx))
	finish()
	require.NoError(t, s.RecordAuthorization(ctx, preauth, "admin", PlatformAntigravity, nil, map[string]any{"access_token": "local", "email": "user@example.invalid"}))
}
