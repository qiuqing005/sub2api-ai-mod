package tlsfingerprint

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/proxyutil"
)

// ConfigureHTTP1Transport installs a bounded, certificate-verifying uTLS dialer.
// This transport speaks HTTP/1.1, including WebSocket Upgrade handshakes.
func ConfigureHTTP1Transport(transport *http.Transport, profile *Profile, proxyURL *url.URL) error {
	if profile != nil && profile.ValidationError != "" {
		return fmt.Errorf("invalid account TLS profile: %s", profile.ValidationError)
	}
	effective := Profile{}
	if profile != nil {
		effective = *profile
	}
	effective.ALPNProtocols = []string{"http/1.1"}
	transport.ForceAttemptHTTP2 = false
	transport.TLSNextProto = make(map[string]func(string, *tls.Conn) http.RoundTripper)
	transport.DialContext = (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	if err := proxyutil.ConfigureTransportProxy(transport, proxyURL); err != nil {
		return err
	}
	var dial func(context.Context, string, string) (net.Conn, error)
	if proxyURL == nil {
		dial = NewDialer(&effective, transport.DialContext).DialTLSContext
	} else {
		switch strings.ToLower(proxyURL.Scheme) {
		case "http", "https":
			dial = NewHTTPProxyDialer(&effective, proxyURL).DialTLSContext
			// net/http must not open a second CONNECT tunnel for HTTPS. Plain
			// HTTP requests still use the configured proxy normally.
			transport.Proxy = func(req *http.Request) (*url.URL, error) {
				if req.URL.Scheme == "http" {
					return proxyURL, nil
				}
				return nil, nil
			}
		case "socks5", "socks5h":
			dial = NewDialer(&effective, transport.DialContext).DialTLSContext
		default:
			return fmt.Errorf("unsupported TLS proxy scheme: %s", proxyURL.Scheme)
		}
	}
	transport.DialTLSContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		return dial(ctx, network, addr)
	}
	return nil
}
