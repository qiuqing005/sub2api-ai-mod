package browserid

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/chatgptcookies"
	"github.com/stretchr/testify/require"
	"golang.org/x/net/http2"
	"golang.org/x/net/http2/hpack"
)

type capturedBrowser struct {
	Hello    tls.ClientHelloInfo
	Protocol string
	Settings []http2.Setting
	Headers  []hpack.HeaderField
	Err      error
}

// Capture actual TLS and HTTP/2 bytes, without a public fingerprint service.
func browserCaptureServer(t *testing.T) (string, *x509.CertPool, <-chan capturedBrowser) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	cert := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{"chatgpt.com"}, NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, &key.PublicKey, key)
	require.NoError(t, err)
	parsed, err := x509.ParseCertificate(der)
	require.NoError(t, err)
	roots := x509.NewCertPool()
	roots.AddCert(parsed)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })
	result := make(chan capturedBrowser, 1)
	go func() {
		var out capturedBrowser
		defer func() { result <- out }()
		conn, err := listener.Accept()
		if err != nil {
			out.Err = err
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
		secured := tls.Server(conn, &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}, NextProtos: []string{"h2"}, GetConfigForClient: func(hello *tls.ClientHelloInfo) (*tls.Config, error) { out.Hello = *hello; return nil, nil }})
		if err := secured.Handshake(); err != nil {
			out.Err = err
			return
		}
		out.Protocol = secured.ConnectionState().NegotiatedProtocol
		preface := make([]byte, len(http2.ClientPreface))
		if _, err := io.ReadFull(secured, preface); err != nil {
			out.Err = err
			return
		}
		if string(preface) != http2.ClientPreface {
			out.Err = io.ErrUnexpectedEOF
			return
		}
		framer := http2.NewFramer(secured, secured)
		if err := framer.WriteSettings(); err != nil {
			out.Err = err
			return
		}
		decoder := hpack.NewDecoder(65536, func(f hpack.HeaderField) { out.Headers = append(out.Headers, f) })
		for {
			frame, err := framer.ReadFrame()
			if err != nil {
				out.Err = err
				return
			}
			switch f := frame.(type) {
			case *http2.SettingsFrame:
				if !f.IsAck() {
					_ = f.ForeachSetting(func(s http2.Setting) error { out.Settings = append(out.Settings, s); return nil })
					_ = framer.WriteSettingsAck()
				}
			case *http2.HeadersFrame:
				if _, err := decoder.Write(f.HeaderBlockFragment()); err != nil {
					out.Err = err
					return
				}
				if !f.HeadersEnded() {
					out.Err = io.ErrShortBuffer
					return
				}
				var block bytes.Buffer
				encoder := hpack.NewEncoder(&block)
				_ = encoder.WriteField(hpack.HeaderField{Name: ":status", Value: "200"})
				_ = encoder.WriteField(hpack.HeaderField{Name: "content-type", Value: "application/json"})
				_ = encoder.WriteField(hpack.HeaderField{Name: "set-cookie", Value: "__cf_bm=account-only; Path=/; Secure; HttpOnly; Max-Age=600"})
				if err := framer.WriteHeaders(http2.HeadersFrameParam{StreamID: f.StreamID, BlockFragment: block.Bytes(), EndHeaders: true}); err != nil {
					out.Err = err
					return
				}
				out.Err = framer.WriteData(f.StreamID, true, []byte(`{"ok":true}`))
				_ = secured.CloseWrite()
				_ = conn.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
				_, _ = io.Copy(io.Discard, secured)
				return
			}
		}
	}()
	return listener.Addr().String(), roots, result
}

func TestVerifiedTemplatesWireContract(t *testing.T) {
	for _, template := range Templates() {
		t.Run(template.ID, func(t *testing.T) {
			addr, roots, captured := browserCaptureServer(t)
			id := Identity{AccountID: 1, Generation: 1, SubjectHash: "local", Seed: "seed", TemplateID: template.ID, Revision: 1, Language: "ja-JP"}
			jar, err := chatgptcookies.NewManagedJar(chatgptcookies.Snapshot{ScopeKey: id.Scope(), Epoch: "1", Revision: 1, ValidUntil: time.Now().Add(time.Hour)}, chatgptcookies.DefaultLimits())
			require.NoError(t, err)
			client, err := NewClient(id, Options{Timeout: 5 * time.Second}, jar)
			require.NoError(t, err)
			client.GetTLSClientConfig().RootCAs = roots
			client.SetDial(func(ctx context.Context, network, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, network, addr)
			})
			defer client.GetClient().CloseIdleConnections()
			resp, err := client.R().SetHeader("Accept", "application/json").Get("https://chatgpt.com/backend-api/accounts/check")
			require.NoError(t, err)
			require.Equal(t, 200, resp.StatusCode)
			require.JSONEq(t, `{"ok":true}`, resp.String())
			wire := <-captured
			require.NoError(t, wire.Err)
			require.Equal(t, "h2", wire.Protocol)
			require.Equal(t, "chatgpt.com", wire.Hello.ServerName)
			require.Contains(t, wire.Hello.SupportedProtos, "h2")
			require.Contains(t, wire.Hello.SupportedVersions, uint16(tls.VersionTLS13))
			header := http.Header{}
			var names, pseudo []string
			for _, f := range wire.Headers {
				header.Add(f.Name, f.Value)
				if strings.HasPrefix(f.Name, ":") {
					pseudo = append(pseudo, f.Name)
				} else {
					names = append(names, f.Name)
				}
			}
			require.Equal(t, template.UserAgent, header.Get("User-Agent"))
			require.Equal(t, "ja-JP,ja;q=0.9,en;q=0.8", header.Get("Accept-Language"))
			require.Equal(t, "cors", header.Get("Sec-Fetch-Mode"))
			require.Empty(t, header.Get("Upgrade-Insecure-Requests"))
			require.Empty(t, header.Get("Sec-Fetch-User"))
			if template.Family == "firefox" {
				require.Equal(t, []string{":method", ":path", ":authority", ":scheme"}, pseudo)
				require.Equal(t, []http2.Setting{{ID: 1, Val: 65536}, {ID: 4, Val: 131072}, {ID: 5, Val: 16384}}, wire.Settings)
				require.Equal(t, []string{"user-agent", "accept", "accept-language"}, names[:3])
				require.Empty(t, header.Get("Sec-Ch-Ua"))
			} else {
				require.Equal(t, []string{":method", ":authority", ":scheme", ":path"}, pseudo)
				require.Equal(t, []http2.Setting{{ID: 1, Val: 65536}, {ID: 2, Val: 0}, {ID: 3, Val: 1000}, {ID: 4, Val: 6291456}, {ID: 6, Val: 262144}}, wire.Settings)
				require.Equal(t, []string{"sec-ch-ua", "sec-ch-ua-mobile", "sec-ch-ua-platform", "user-agent"}, names[:4])
				require.Equal(t, `"`+template.Platform+`"`, header.Get("Sec-Ch-Ua-Platform"))
			}
			url, _ := url.Parse("https://chatgpt.com/backend-api/accounts/check")
			require.Len(t, jar.Cookies(url), 1)
			require.NotEmpty(t, jar.ExportSnapshot(time.Now()).Entries)
		})
	}
}

func TestIdentityFallbackStaysScoped(t *testing.T) {
	for _, name := range []string{"ff120-win10", "chrome120-win11", "future-browser"} {
		id := Identity{AccountID: 22, Generation: 3, SubjectHash: "subject", Seed: "stable", TemplateID: name, Revision: 999, Language: "invalid"}
		resolved, template, err := id.Resolve()
		require.NoError(t, err)
		require.Equal(t, id.Scope(), resolved.Scope())
		require.True(t, resolved.Fallback)
		if strings.HasPrefix(name, "ff") {
			require.Equal(t, "firefox", template.Family)
		}
		if strings.HasPrefix(name, "chrome") {
			require.Equal(t, "chrome", template.Family)
		}
	}
}
