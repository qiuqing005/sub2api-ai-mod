//go:build unit

package service

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/antigravity"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/stretchr/testify/require"
)

func TestAntigravityQuotaHonorsTLSFingerprint(t *testing.T) {
	hellos := make(chan []uint16, 4)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("untrusted certificate must be rejected")
	}))
	server.Config.ErrorLog = log.New(io.Discard, "", 0)
	server.TLS = &tls.Config{GetConfigForClient: func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
		hellos <- append([]uint16(nil), hello.CipherSuites...)
		return nil, nil
	}}
	server.StartTLS()
	defer server.Close()
	urls, availability := antigravity.BaseURLs, antigravity.DefaultURLAvailability
	defer func() { antigravity.BaseURLs, antigravity.DefaultURLAvailability = urls, availability }()
	antigravity.BaseURLs = []string{server.URL}
	antigravity.DefaultURLAvailability = antigravity.NewURLAvailability(time.Minute)
	upstream := &antigravityLocalTLSUpstream{t: t}
	fetcher := NewAntigravityQuotaFetcher(nil, nil, NewAntigravityClientFactory(upstream, nil))
	_, err := fetcher.FetchQuota(context.Background(), &Account{
		ID: 19, Platform: PlatformAntigravity, Type: AccountTypeOAuth,
		Credentials: map[string]any{"access_token": "local-test", "project_id": "local"},
		Extra:       map[string]any{"enable_tls_fingerprint": true},
	}, "")
	require.Error(t, err)
	select {
	case suites := <-hellos:
		require.GreaterOrEqual(t, len(suites), 3)
		require.Equal(t, []uint16{0x1301, 0x1302, 0x1303}, suites[:3], "enabled account must send the configured Node TLS profile")
	case <-time.After(time.Second):
		t.Fatal("quota path did not perform TLS")
	}
}

type antigravityLocalTLSUpstream struct {
	t      *testing.T
	target string
}

func (u *antigravityLocalTLSUpstream) Do(r *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	return http.DefaultClient.Do(r)
}

func (u *antigravityLocalTLSUpstream) DoWithTLS(r *http.Request, proxy string, accountID int64, n int, profile *tlsfingerprint.Profile) (*http.Response, error) {
	require.Equal(u.t, int64(19), accountID)
	require.NotNil(u.t, profile)
	if u.target != "" {
		r = r.Clone(r.Context())
		endpoint, err := url.Parse(u.target)
		require.NoError(u.t, err)
		r.URL.Scheme, r.URL.Host = endpoint.Scheme, endpoint.Host
	}
	tr := &http.Transport{}
	require.NoError(u.t, tlsfingerprint.ConfigureHTTP1Transport(tr, profile, nil))
	defer tr.CloseIdleConnections()
	return (&http.Client{Transport: tr}).Do(r)
}

func TestAntigravityTLSLocalEndToEnd(t *testing.T) {
	if os.Getenv("SUB2API_TLS_TEST_CHILD") != "1" {
		cmd := exec.Command(os.Args[0], "-test.run=^TestAntigravityTLSLocalEndToEnd$", "-test.v")
		cmd.Env = append(os.Environ(), "SUB2API_TLS_TEST_CHILD=1", "GODEBUG=x509usefallbackroots=1")
		output, err := cmd.CombinedOutput()
		require.NoError(t, err, "%s", output)
		return
	}
	calls := make(map[string]int)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls[r.URL.Path]++
		require.Equal(t, "HTTP/1.1", r.Proto)
		require.NotContains(t, r.UserAgent(), "Mozilla/5.0")
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "retrieveUserQuotaSummary"):
			_, _ = w.Write([]byte(`{"groups":[{"displayName":"Gemini","buckets":[{"window":"weekly","remainingFraction":0.8}]}]}`))
		case strings.HasSuffix(r.URL.Path, "fetchAvailableModels"):
			_, _ = w.Write([]byte(`{"models":{"gemini-3.8-flash":{"quotaInfo":{"remainingFraction":0.8}}}}`))
		case strings.HasSuffix(r.URL.Path, "loadCodeAssist"):
			_, _ = w.Write([]byte(`{"paidTier":{"id":"g1-pro-tier"}}`))
		default:
			_, _ = w.Write([]byte(`{"userSettings":{}}`))
		}
	}))
	defer server.Close()
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	// Trust exists only in this test subprocess; certificate verification stays on.
	x509.SetFallbackRoots(roots)
	urls := antigravity.BaseURLs
	antigravity.BaseURLs = []string{server.URL}
	defer func() { antigravity.BaseURLs = urls }()
	factory := NewAntigravityClientFactory(&antigravityLocalTLSUpstream{t: t, target: server.URL}, nil)
	a := &Account{ID: 19, Platform: PlatformAntigravity, Type: AccountTypeOAuth, Credentials: map[string]any{"access_token": "local-test", "project_id": "local"}, Extra: map[string]any{"enable_tls_fingerprint": true}}
	quota, err := NewAntigravityQuotaFetcher(nil, nil, factory).FetchQuota(context.Background(), a, "")
	require.NoError(t, err)
	require.Len(t, quota.UsageInfo.AntigravityQuotaGroups, 1)
	require.Contains(t, quota.UsageInfo.AntigravityQuota, "gemini-3.8-flash")
	require.Equal(t, AntigravityPrivacySet, setAntigravityAccountPrivacy(context.Background(), "local-test", "local", "", a, factory))
	for _, path := range []string{"retrieveUserQuotaSummary", "fetchAvailableModels", "loadCodeAssist", "setUserSettings", "fetchUserInfo"} {
		require.Positive(t, calls["/v1internal:"+path], path)
	}
}
