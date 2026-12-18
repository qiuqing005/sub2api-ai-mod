package geminicli

import (
	"context"
	"net/http"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/browserid"
	"github.com/Wei-Shaw/sub2api/internal/pkg/httpclient"
	"github.com/Wei-Shaw/sub2api/internal/pkg/servertiming"
	"github.com/Wei-Shaw/sub2api/internal/util/urlvalidator"
	"github.com/imroc/req/v3"
)

// OAuthHTTPClient keeps Drive and Resource Manager on the operation's proxy
// and TLS transport, with their own timeouts and redirect checks.
func OAuthHTTPClient(ctx context.Context, proxyURL string, timeout time.Duration, validateResolvedIP bool) (*http.Client, error) {
	client, lang, err := browserid.OAuthOperationClient(ctx)
	if err != nil {
		return nil, err
	}
	if client == nil {
		return httpclient.GetClient(httpclient.Options{
			ProxyURL:           proxyURL,
			Timeout:            timeout,
			ValidateResolvedIP: validateResolvedIP,
		})
	}
	transport := req.HttpRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		// Check every redirect hop, just like httpclient's validated transport.
		if validateResolvedIP {
			if err := urlvalidator.ValidateResolvedIP(r.URL.Hostname()); err != nil {
				return nil, err
			}
		}
		r = r.Clone(r.Context())
		// Drive relies on net/http's default UA. req has a different default.
		if _, set := r.Header["User-Agent"]; !set {
			r.Header.Set("User-Agent", "Go-http-client/1.1")
		}
		if lang != "" {
			r.Header.Set("Accept-Language", lang)
		}
		return client.GetTransport().RoundTrip(r)
	})
	return &http.Client{Transport: servertiming.WrapRoundTripper(transport), Timeout: timeout}, nil
}
