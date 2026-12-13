package tlsfingerprint

import (
	"context"
	"crypto/tls"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestTLSFingerprintTransportClientHelloAndCertificateValidation(t *testing.T) {
	hellos := make(chan *tls.ClientHelloInfo, 1)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("an untrusted certificate must not reach HTTP")
	}))
	server.Config.ErrorLog = log.New(io.Discard, "", 0)
	server.TLS = &tls.Config{GetConfigForClient: func(info *tls.ClientHelloInfo) (*tls.Config, error) {
		hellos <- info
		return nil, nil
	}}
	server.StartTLS()
	defer server.Close()
	profile := &Profile{Name: "test", CipherSuites: []uint16{0x1301, 0x1302}, ALPNProtocols: []string{"h2"}}
	transport := &http.Transport{}
	require.NoError(t, ConfigureHTTP1Transport(transport, profile, nil))
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 3 * time.Second}
	response, err := client.Get(server.URL)
	require.Error(t, err)
	require.Nil(t, response)
	require.Contains(t, err.Error(), "certificate")
	select {
	case hello := <-hellos:
		require.Equal(t, []uint16{0x1301, 0x1302}, hello.CipherSuites)
		require.Equal(t, []string{"http/1.1"}, hello.SupportedProtos)
	case <-time.After(time.Second):
		t.Fatal("TLS ClientHello was not received")
	}
	require.Equal(t, []string{"h2"}, profile.ALPNProtocols, "shared profile must remain immutable")
}

func TestTLSFingerprintHTTPProxyCONNECTCancellation(t *testing.T) {
	connected := make(chan struct{})
	release := make(chan struct{})
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		require.Equal(t, http.MethodConnect, req.Method)
		close(connected)
		<-release
	}))
	defer proxy.Close()
	defer close(release)
	proxyURL, err := url.Parse(proxy.URL)
	require.NoError(t, err)
	transport := &http.Transport{}
	require.NoError(t, ConfigureHTTP1Transport(transport, &Profile{}, proxyURL))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		conn, dialErr := transport.DialTLSContext(ctx, "tcp", "upstream.invalid:443")
		if conn != nil {
			_ = conn.Close()
		}
		done <- dialErr
	}()
	select {
	case <-connected:
	case <-time.After(2 * time.Second):
		t.Fatal("configured proxy was not contacted")
	}
	cancel()
	select {
	case dialErr := <-done:
		require.Error(t, dialErr)
	case <-time.After(time.Second):
		t.Fatal("canceled CONNECT handshake did not exit")
	}
}

func TestTLSFingerprintHTTPSProxyStartsWithTLS(t *testing.T) {
	hellos := make(chan bool, 1)
	proxy := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("untrusted HTTPS proxy must not receive CONNECT credentials")
	}))
	proxy.Config.ErrorLog = log.New(io.Discard, "", 0)
	proxy.TLS = &tls.Config{GetConfigForClient: func(info *tls.ClientHelloInfo) (*tls.Config, error) {
		hellos <- true
		return nil, nil
	}}
	proxy.StartTLS()
	defer proxy.Close()
	proxyURL, err := url.Parse(proxy.URL)
	require.NoError(t, err)
	transport := &http.Transport{}
	require.NoError(t, ConfigureHTTP1Transport(transport, &Profile{}, proxyURL))
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	conn, err := transport.DialTLSContext(ctx, "tcp", net.JoinHostPort("upstream.invalid", "443"))
	require.Nil(t, conn)
	require.ErrorContains(t, err, "TLS handshake with proxy")
	select {
	case <-hellos:
	case <-time.After(time.Second):
		t.Fatal("HTTPS proxy was not contacted with TLS")
	}
}
