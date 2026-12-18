package browserid

import (
	"context"
	"errors"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/proxyurl"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/imroc/req/v3"
)

type oauthTLSClientKey struct{}

// WithOAuthTLS scopes a TLS-only client to one refresh, without manufacturing
// a browser identity or modifying a proxy-shared client.
func WithOAuthTLS(ctx context.Context, proxyURL string, profile *tlsfingerprint.Profile) (context.Context, func(), error) {
	proxy, _, err := proxyurl.Parse(proxyURL)
	if err != nil {
		return ctx, nil, err
	}
	client := req.C().SetCookieJar(nil).SetTimeout(0)
	if err := tlsfingerprint.ConfigureReq(client, profile); err != nil {
		return ctx, nil, err
	}
	if proxy != "" {
		client.SetProxyURL(proxy)
	}
	return context.WithValue(ctx, oauthTLSClientKey{}, client), client.GetClient().CloseIdleConnections, nil
}

// OAuthOperationClient returns nil when the original client pool should be used.
func OAuthOperationClient(ctx context.Context) (*req.Client, string, error) {
	if lease := Operation(ctx); lease != nil {
		if lease.Client == nil {
			return nil, "", errors.New("OAuth transport unavailable")
		}
		lang, _ := Language(lease.Identity.Language)
		return lease.Client, lang, nil
	}
	client, _ := ctx.Value(oauthTLSClientKey{}).(*req.Client)
	return client, "", nil
}

func NativeOAuthRequest(ctx context.Context, proxyURL string, fallback func(string) (*req.Client, error), timeout time.Duration) (*req.Request, context.CancelFunc, error) {
	client, lang, err := OAuthOperationClient(ctx)
	if err != nil {
		return nil, nil, err
	}
	if client == nil {
		client, err = fallback(proxyURL)
		if err != nil {
			return nil, nil, err
		}
		return client.R().SetContext(ctx), func() {}, nil
	}
	// A preauthorization client may also serve browser navigation. Only
	// reuse its transport, never its cookies or navigation callbacks.
	if len(client.Headers) != 0 || client.GetClient().Jar != nil {
		native := req.C().SetCookieJar(nil).SetTimeout(0)
		native.GetClient().Transport = client.GetTransport()
		client = native
	}
	requestCtx, cancel := context.WithTimeout(ctx, timeout)
	request := client.R().SetContext(requestCtx)
	if lang != "" {
		request.SetHeader("Accept-Language", lang)
	}
	return request, cancel, nil
}
