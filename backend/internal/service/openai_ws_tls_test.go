package service

import (
	"context"
	"net/http"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/stretchr/testify/require"
)

type accountTLSDialerRecorder struct {
	normalCalls int
	tlsCalls    int
	accountID   int64
	profile     *tlsfingerprint.Profile
}

func (d *accountTLSDialerRecorder) Dial(context.Context, string, http.Header, string) (openAIWSClientConn, int, http.Header, error) {
	d.normalCalls++
	return &openAIWSFakeConn{}, 0, nil, nil
}

func (d *accountTLSDialerRecorder) DialWithTLS(_ context.Context, _ string, _ http.Header, _ string, accountID int64, profile *tlsfingerprint.Profile) (openAIWSClientConn, int, http.Header, error) {
	d.tlsCalls++
	d.accountID, d.profile = accountID, profile
	return &openAIWSFakeConn{}, 0, nil, nil
}

func TestOpenAIWSAccountTLSDispatchAndPoolDial(t *testing.T) {
	dialer := &accountTLSDialerRecorder{}
	profile := &tlsfingerprint.Profile{Name: "account-profile"}
	_, _, _, err := dialOpenAIWSWithTLS(t.Context(), dialer, "wss://example.com", nil, "", 42, nil)
	require.NoError(t, err)
	require.Equal(t, 1, dialer.normalCalls)
	pool := newOpenAIWSConnPool(nil)
	t.Cleanup(pool.Close)
	pool.setClientDialerForTest(dialer)
	req := openAIWSAcquireRequest{
		Account: &Account{ID: 42, Platform: PlatformOpenAI, Concurrency: 2},
		WSURL:   "wss://example.com", TLSProfile: profile,
	}
	conn, err := pool.dialConn(t.Context(), req)
	require.NoError(t, err)
	defer conn.close()
	require.Equal(t, 1, dialer.tlsCalls)
	require.Equal(t, int64(42), dialer.accountID)
	require.Equal(t, profile, dialer.profile)
	require.True(t, conn.matchesHandshakeCompatibility(normalizeOpenAIWSAcquireCompatibility(req)))
}

func TestOpenAIWSAccountTLSCompatibilityChangesWithoutClosingActiveConnection(t *testing.T) {
	profile := &tlsfingerprint.Profile{Name: "same-name", CipherSuites: []uint16{0x1301}}
	req := openAIWSAcquireRequest{Account: &Account{ID: 1}, WSURL: "wss://example.com", TLSProfile: profile}
	conn := newOpenAIWSConn("active", 1, &openAIWSFakeConn{}, nil)
	defer conn.close()
	conn.handshakeCompatibility = normalizeOpenAIWSAcquireCompatibility(req)
	require.True(t, conn.tryAcquire())
	changed := req
	changed.TLSProfile = &tlsfingerprint.Profile{Name: "same-name", CipherSuites: []uint16{0x1302}}
	require.False(t, conn.matchesHandshakeCompatibility(normalizeOpenAIWSAcquireCompatibility(changed)))
	require.False(t, sameOpenAIWSPrewarmTarget(req, changed))
	changed = req
	changed.ProxyURL = "http://127.0.0.1:8080"
	require.False(t, conn.matchesHandshakeCompatibility(normalizeOpenAIWSAcquireCompatibility(changed)))
	changed = req
	changed.TLSProfile = nil
	require.False(t, conn.matchesHandshakeCompatibility(normalizeOpenAIWSAcquireCompatibility(changed)))
	require.NoError(t, conn.writeJSONWithTimeout(t.Context(), map[string]string{"type": "test"}, 0))
}

func TestOpenAIWSAccountTLSClientIsolation(t *testing.T) {
	d := newDefaultOpenAIWSClientDialer().(*coderOpenAIWSClientDialer)
	profile := &tlsfingerprint.Profile{Name: "test", CipherSuites: []uint16{0x1301}}
	first, err := d.tlsHTTPClient("", 1, profile)
	require.NoError(t, err)
	same, err := d.tlsHTTPClient("", 1, profile)
	require.NoError(t, err)
	require.Same(t, first, same)
	other, err := d.tlsHTTPClient("", 2, profile)
	require.NoError(t, err)
	require.NotSame(t, first, other)
	changed := *profile
	changed.CipherSuites = []uint16{0x1302}
	updated, err := d.tlsHTTPClient("", 1, &changed)
	require.NoError(t, err)
	require.NotSame(t, first, updated)
	proxied, err := d.tlsHTTPClient("http://127.0.0.1:8080", 1, profile)
	require.NoError(t, err)
	require.NotSame(t, first, proxied)
	_, err = d.tlsHTTPClient("invalid://proxy", 1, profile)
	require.Error(t, err)
	_, err = d.tlsHTTPClient("", 0, profile)
	require.Error(t, err)
}
