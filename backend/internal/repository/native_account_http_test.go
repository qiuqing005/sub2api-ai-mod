//go:build unit

package repository

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/browserid"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestBrowserIdentityPostgresNativeAccountRoundTrip(t *testing.T) {
	client, db, store, _, _ := browserPostgresFixture(t)
	ctx := t.Context()
	_, err := db.Exec(`CREATE TABLE settings(id bigserial primary key, key text unique, value text NOT NULL, updated_at timestamptz default now())`)
	require.NoError(t, err)
	repo := NewAdminAccountRepository(client, db, nil)
	settings := &settingRepository{client: client}
	profiles := service.NewTLSFingerprintProfileService(NewTLSFingerprintProfileRepository(client), nil)
	cfg := &config.Config{}
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	ids, err := service.ProvideBrowserIdentityService(store, settings, repo, nil, cfg, profiles)
	require.NoError(t, err)
	received := make(chan http.Header, 8)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received <- r.Header.Clone()
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet {
			io.WriteString(w, `{"models":[{"name":"models/gemini-test"}]}`)
			return
		}
		io.WriteString(w, `{"candidates":[{"content":{"role":"model","parts":[{"text":"local-ok"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":1,"candidatesTokenCount":2}}`)
	}))
	defer server.Close()
	var oauth []*service.Account
	for i, platform := range []string{service.PlatformGemini, service.PlatformGrok} {
		a := &service.Account{Name: platform, Platform: platform, Type: service.AccountTypeOAuth,
			Status: service.StatusActive, Concurrency: 3,
			Credentials: map[string]any{"sub": platform + "-local", "access_token": "fixture", "base_url": server.URL},
			Extra:       map[string]any{"browser_id_mode": "auto", "enable_tls_fingerprint": true, "unrelated": "keep"}}
		require.NoError(t, repo.Create(ctx, a))
		require.Positive(t, a.GetTLSFingerprintProfileID())
		saved, err := repo.GetByID(ctx, a.ID)
		require.NoError(t, err)
		require.Equal(t, service.BrowserIdentityForAccount(a), service.BrowserIdentityForAccount(saved))
		require.Equal(t, a.ID, profiles.ResolveTLSProfile(saved).AccountID)
		if i > 0 {
			require.NotEqual(t, oauth[0].GetTLSFingerprintProfileID(), saved.GetTLSFingerprintProfileID())
			require.NotEqual(t, oauth[0].GetExtraString("browser_id_seed"), saved.GetExtraString("browser_id_seed"))
		}
		oauth = append(oauth, saved)
	}
	legacy, err := client.Account.Create().SetName("legacy-key").SetPlatform(service.PlatformOpenAI).SetType(service.AccountTypeAPIKey).
		SetExtra(map[string]any{"enable_tls_fingerprint": true, "tls_fingerprint_profile_id": 741}).Save(ctx)
	require.NoError(t, err)
	_, err = repo.BulkUpdate(ctx, []int64{oauth[0].ID, oauth[1].ID, legacy.ID}, service.AccountBulkUpdate{
		Extra: map[string]any{"browser_id_mode": "custom", "browser_id_template": "ff120-macos", "browser_id_lang": "zh-CN",
			"enable_tls_fingerprint": true, "tls_fingerprint_profile_id": oauth[0].GetTLSFingerprintProfileID(), "batch": true}})
	require.NoError(t, err)
	require.NoError(t, repo.UpdateExtra(ctx, legacy.ID, map[string]any{"enable_tls_fingerprint": false, "other": "ok"}))
	key, err := repo.GetByID(ctx, legacy.ID)
	require.NoError(t, err)
	require.False(t, key.IsTLSFingerprintEnabled())
	require.Empty(t, key.GetExtraString("browser_id_mode"))
	require.Equal(t, int64(741), key.GetTLSFingerprintProfileID())
	require.Equal(t, true, key.Extra["enable_tls_fingerprint"])
	require.Equal(t, true, key.Extra["batch"])
	require.Equal(t, "ok", key.GetExtraString("other"))
	key.Extra = map[string]any{"another": "edit"}
	require.NoError(t, repo.Update(service.WithBrowserIdentityEdit(ctx), key))
	key, err = repo.GetByID(ctx, legacy.ID)
	require.NoError(t, err)
	require.Equal(t, int64(741), key.GetTLSFingerprintProfileID())
	require.NoError(t, NewTLSFingerprintProfileRepository(client).(*tlsFingerprintProfileRepository).EnsureAccountProfiles(ctx))
	count, err := client.TLSFingerprintProfile.Query().Count(ctx)
	require.NoError(t, err)
	require.Equal(t, 2, count)
	for i, a := range oauth {
		fresh, err := repo.GetByID(ctx, a.ID)
		require.NoError(t, err)
		require.Equal(t, "zh-CN", fresh.GetExtraString("browser_id_lang"))
		require.Equal(t, "keep", fresh.GetExtraString("unrelated"))
		require.Equal(t, a.GetTLSFingerprintProfileID(), fresh.GetTLSFingerprintProfileID())
		op, release, err := ids.AcquireAccount(ctx, fresh)
		require.NoError(t, err)
		require.NotNil(t, browserid.Operation(op))
		require.Equal(t, service.BrowserIdentityForAccount(fresh), browserid.Operation(op).Identity)
		release()
		oauth[i] = fresh
	}
	gemini := service.ProvideGeminiMessagesCompatService(nil, nil, nil, nil,
		service.NewGeminiTokenProvider(nil, nil, nil), nil, NewHTTPUpstream(cfg), nil, cfg, ids)
	payload := []byte(`{"contents":[{"role":"user","parts":[{"text":"local"}]}]}`)
	rc := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rc)
	c.Request = httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(payload))
	_, err = gemini.ForwardNative(ctx, c, oauth[0], "gemini-test", "generateContent", false, payload)
	require.NoError(t, err)
	require.Contains(t, rc.Body.String(), "local-ok")
	require.Zero(t, ids.Stats().Leases)
	result, err := gemini.ForwardListModels(ctx, oauth[0])
	require.NoError(t, err)
	require.Contains(t, string(result.Body), "models/gemini-test")
	require.Len(t, received, 2)
	for range 2 {
		headers := <-received
		require.Equal(t, "Bearer fixture", headers.Get("Authorization"))
		require.True(t, strings.HasPrefix(headers.Get("Accept-Language"), "zh-CN"))
		require.Empty(t, headers.Get("Cookie"))
		require.Empty(t, headers.Get("Sec-Fetch-Mode"))
	}
	_, err = db.Exec(`INSERT INTO settings(key,value) VALUES('browser_identity_enabled','false')`)
	require.NoError(t, err)
	_, err = gemini.ForwardListModels(ctx, oauth[0])
	require.NoError(t, err)
	require.Len(t, received, 1)
	require.Empty(t, (<-received).Get("Accept-Language"))
	require.Zero(t, ids.Stats().Leases)
}

func TestNativeBrowserUpstreamTransportGuardrails(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "/stream", http.StatusFound)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: first\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer server.Close()
	a := &service.Account{ID: 16, Type: service.AccountTypeOAuth, Platform: service.PlatformGemini, Extra: map[string]any{"browser_id_mode": "auto"}}
	require.NoError(t, service.NormalizeBrowserIdentityRecord(ctx, nil, a))
	id := service.BrowserIdentityForAccount(a)
	client, err := browserid.NewClient(id, browserid.Options{NativeAPI: true, HeaderTimeout: 2 * time.Second}, nil)
	require.NoError(t, err)
	client.GetTLSClientConfig().RootCAs = server.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	defer client.GetClient().CloseIdleConnections()
	up := NewHTTPUpstream(&config.Config{}).(*httpUpstreamService)
	ctx = browserid.WithOperation(ctx, &browserid.Lease{Client: client, Identity: id})
	req, err := http.NewRequestWithContext(service.WithHTTPUpstreamRedirectsDisabled(ctx), http.MethodGet, server.URL+"/redirect", nil)
	require.NoError(t, err)
	_, err = up.DoWithBrowser(req, a.ID+1)
	require.ErrorIs(t, err, browserid.ErrRetiredIdentity)
	_, err = up.DoWithBrowser(req.WithContext(service.WithHTTPUpstreamPublicHostsOnly(ctx)), a.ID)
	require.Error(t, err)
	resp, err := up.DoWithBrowser(req, a.ID)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.Equal(t, http.StatusFound, resp.StatusCode)
	req, err = http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/stream", nil)
	require.NoError(t, err)
	resp, err = up.DoWithBrowser(req, a.ID)
	require.NoError(t, err)
	defer resp.Body.Close()
	data := make([]byte, len("data: first\n\n"))
	_, err = io.ReadFull(resp.Body, data)
	require.NoError(t, err)
	require.Equal(t, "data: first\n\n", string(data))
	cancel()
	require.NoError(t, resp.Body.Close())
}
