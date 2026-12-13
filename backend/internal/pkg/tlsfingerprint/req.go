package tlsfingerprint

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"strings"

	"github.com/imroc/req/v3"
	utls "github.com/refraction-networking/utls"
)

// ConfigureReq uses a fresh, mutable ClientHello spec for every handshake.
// Sharing ApplyPreset's spec between concurrent connections is unsafe.
func ConfigureReq(client *req.Client, profile *Profile) error {
	if profile == nil || profile.ValidationError != "" {
		return fmt.Errorf("invalid account TLS profile")
	}
	profile = cloneProfile(profile)
	client.SetTLSHandshake(func(ctx context.Context, addr string, plain net.Conn) (net.Conn, *tls.ConnectionState, error) {
		host, _, err := net.SplitHostPort(addr)
		if err != nil {
			// req supplies the TLS hostname without a port on direct connections.
			host = strings.Trim(addr, "[]")
		}
		config := client.GetTLSClientConfig()
		conn := utls.UClient(plain, &utls.Config{ServerName: host, RootCAs: config.RootCAs, InsecureSkipVerify: config.InsecureSkipVerify}, utls.HelloCustom)
		if err := conn.ApplyPreset(buildClientHelloSpecFromProfile(profile)); err != nil {
			_ = plain.Close()
			return nil, nil, err
		}
		if err := conn.HandshakeContext(ctx); err != nil {
			_ = plain.Close()
			return nil, nil, err
		}
		state := conn.ConnectionState()
		return conn, &tls.ConnectionState{
			Version: state.Version, HandshakeComplete: state.HandshakeComplete,
			DidResume: state.DidResume, CipherSuite: state.CipherSuite,
			NegotiatedProtocol: state.NegotiatedProtocol, NegotiatedProtocolIsMutual: state.NegotiatedProtocolIsMutual,
			ServerName: state.ServerName, PeerCertificates: state.PeerCertificates,
			VerifiedChains: state.VerifiedChains, OCSPResponse: state.OCSPResponse,
			SignedCertificateTimestamps: state.SignedCertificateTimestamps, TLSUnique: state.TLSUnique,
		}, nil
	})
	return nil
}
