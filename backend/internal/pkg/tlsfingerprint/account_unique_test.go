package tlsfingerprint

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/imroc/req/v3"
	"github.com/stretchr/testify/require"
)

func TestAccountUniqueTLSRealHandshakes(t *testing.T) {
	// Include every extension mask, the first signature permutation, and the
	// highest supported slot. The peer verifies real negotiated handshakes.
	ids := []int64{64, 65, 128, int64(UniqueAccountFingerprintCapacity - 1)}
	for id := int64(1); id < 64; id++ {
		ids = append(ids, id)
	}
	hellos := make(chan *tls.ClientHelloInfo, len(ids)*2)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("ok")) }))
	server.TLS = &tls.Config{GetConfigForClient: func(h *tls.ClientHelloInfo) (*tls.Config, error) {
		hellos <- h
		return nil, nil
	}}
	server.StartTLS()
	defer server.Close()
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	seen := map[string]bool{}
	seenJA4 := map[string]bool{}
	for _, id := range ids {
		profile := ForAccountUniqueVariant(nil, id)
		client := req.C()
		client.GetTLSClientConfig().RootCAs = roots
		require.NoError(t, ConfigureReq(client, profile))
		resp, err := client.R().Get(server.URL)
		require.NoError(t, err, "account=%d", id)
		require.Equal(t, "ok", resp.String())
		h := <-hellos
		require.Equal(t, profile.CipherSuites, h.CipherSuites)
		wire := &Profile{CipherSuites: h.CipherSuites, Extensions: h.Extensions, ALPNProtocols: h.SupportedProtos, SupportedVersions: h.SupportedVersions}
		for _, value := range h.SupportedCurves {
			wire.Curves = append(wire.Curves, uint16(value))
		}
		for _, value := range h.SupportedPoints {
			wire.PointFormats = append(wire.PointFormats, uint16(value))
		}
		for _, value := range h.SignatureSchemes {
			wire.SignatureAlgorithms = append(wire.SignatureAlgorithms, uint16(value))
		}
		fp, err := Fingerprint(wire)
		require.NoError(t, err)
		require.False(t, seenJA4[fp.JA4Raw], "actual JA4 canonical inputs must differ across accounts")
		seenJA4[fp.JA4Raw] = true
		key := fmt.Sprint(h.CipherSuites)
		require.False(t, seen[key], "actual ClientHello must differ across accounts")
		seen[key] = true
		client.GetClient().CloseIdleConnections()
	}
}

func TestAccountUniqueTLSConcurrentHandshakes(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("ok")) }))
	defer server.Close()
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	client := req.C()
	client.GetTLSClientConfig().RootCAs = roots
	require.NoError(t, ConfigureReq(client, ForAccountUniqueVariant(nil, 65)))
	defer client.GetClient().CloseIdleConnections()
	var wg sync.WaitGroup
	errs := make(chan error, 20)
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); _, err := client.R().Get(server.URL); errs <- err }()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}
	require.Error(t, ConfigureHTTP1Transport(&http.Transport{}, ForAccountUniqueVariant(nil, int64(UniqueAccountFingerprintCapacity)), nil))
	require.Error(t, ConfigureReq(req.C(), ForAccountUniqueVariant(nil, int64(UniqueAccountFingerprintCapacity))))
}

func TestAccountUniqueTLSThroughHTTPProxy(t *testing.T) {
	hellos := make(chan *tls.ClientHelloInfo, 1)
	target := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "ok") }))
	target.TLS = &tls.Config{GetConfigForClient: func(h *tls.ClientHelloInfo) (*tls.Config, error) { hellos <- h; return nil, nil }}
	target.StartTLS()
	defer target.Close()
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			http.Error(w, "CONNECT required", 400)
			return
		}
		backend, err := net.DialTimeout("tcp", target.Listener.Addr().String(), time.Second)
		if err != nil {
			http.Error(w, err.Error(), 502)
			return
		}
		defer backend.Close()
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		io.WriteString(conn, "HTTP/1.1 200 Connection Established\r\n\r\n")
		go io.Copy(backend, conn)
		io.Copy(conn, backend)
	}))
	defer proxy.Close()
	roots := x509.NewCertPool()
	roots.AddCert(target.Certificate())
	client := req.C().SetProxyURL(proxy.URL).SetTimeout(3 * time.Second)
	client.GetTLSClientConfig().RootCAs = roots
	base := &Profile{ALPNProtocols: []string{"h2", "http/1.1"}}
	profile := ForAccountUniqueVariant(base, 103)
	require.Equal(t, []string{"h2", "http/1.1"}, base.ALPNProtocols)
	require.NoError(t, ConfigureReq(client, profile))
	defer client.GetClient().CloseIdleConnections()
	response, err := client.R().Get(target.URL)
	require.NoError(t, err)
	require.Equal(t, "ok", response.String())
	hello := <-hellos
	require.Equal(t, profile.CipherSuites, hello.CipherSuites)
	require.Equal(t, []string{"http/1.1"}, hello.SupportedProtos)
}
