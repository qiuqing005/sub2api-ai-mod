package service

import (
	"context"
	"errors"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/browserid"
	"github.com/gin-gonic/gin"
)

// Native APIs keep their own authentication, User-Agent and streaming headers.
// The shared HTTP upstream still owns host checks, redirects and cancellation.
type nativeBrowserUpstream interface {
	BrowserHeaderTimeout(*http.Request) time.Duration
	DoWithBrowser(*http.Request, int64) (*http.Response, error)
}

func nativeBrowserEnabled(a *Account) bool {
	if !BrowserIdentityEligible(a) || (a.Platform != PlatformGemini && a.Platform != PlatformGrok) {
		return false
	}
	mode := a.GetExtraString("browser_id_mode")
	return mode == "auto" || mode == "custom"
}

func (s *BrowserIdentityService) nativeOAuthOperation(ctx context.Context, a *Account, proxy string, proxies ProxyRepository) (context.Context, func(), error) {
	if nativeBrowserEnabled(a) || browserid.Operation(ctx) != nil {
		if s == nil {
			return ctx, nil, errors.New("account browser transport is unavailable")
		}
		op, release, err := s.acquireAccount(ctx, a, true, 0)
		if err != nil || browserid.Operation(op) != nil {
			return op, release, err
		}
		release()
	}
	if !a.IsTLSFingerprintEnabled() {
		return ctx, func() {}, nil
	}
	// A TLS-only refresh must not fall back to a direct connection.
	if a.ProxyID != nil && proxy == "" {
		var err error
		proxy, err = resolveConfiguredProxyURL(ctx, proxies, a.ProxyID, a.Proxy)
		if err != nil {
			return ctx, nil, err
		}
	}
	var profiles *TLSFingerprintProfileService
	if s != nil {
		profiles = s.profiles
	}
	return browserid.WithOAuthTLS(ctx, proxy, profiles.ResolveTLSProfile(a))
}

// A stream can still be using the transport long after headers have arrived.
type nativeBrowserBody struct {
	io.ReadCloser
	release func()
	once    sync.Once
	err     error
}

func (b *nativeBrowserBody) Close() error {
	b.once.Do(func() {
		defer b.release()
		b.err = b.ReadCloser.Close()
	})
	return b.err
}

func (s *BrowserIdentityService) doNativeRequest(upstream HTTPUpstream, req *http.Request, proxy string, a *Account, concurrency int, observer *gin.Context) (*http.Response, error) {
	browser := nativeBrowserEnabled(a)
	if (browser || a.IsTLSFingerprintEnabled()) && a.ProxyID != nil && proxy == "" {
		var proxies ProxyRepository
		if s != nil {
			proxies = s.proxies
		}
		var err error
		proxy, err = resolveConfiguredProxyURL(req.Context(), proxies, a.ProxyID, a.Proxy)
		if err != nil {
			return nil, err
		}
	}
	if browser {
		if a.ProxyID == nil && proxy != "" {
			return nil, browserid.ErrRetiredIdentity
		}
		transport, ok := upstream.(nativeBrowserUpstream)
		if !ok || s == nil {
			return nil, errors.New("account browser transport is unavailable")
		}
		ctx, release, err := s.acquireAccount(req.Context(), a, true, transport.BrowserHeaderTimeout(req))
		if err != nil {
			return nil, err
		}
		if lease := browserid.Operation(ctx); lease != nil {
			r := req.Clone(ctx)
			if language, ok := browserid.Language(lease.Identity.Language); ok && r.Header.Get("Accept-Language") == "" {
				r.Header.Set("Accept-Language", language)
			}
			observeUsageIdentity(observer, a, r, "browser", "")
			resp, err := transport.DoWithBrowser(r, a.ID)
			if err != nil || resp == nil || resp.Body == nil {
				release()
				return resp, err
			}
			resp.Body = &nativeBrowserBody{ReadCloser: resp.Body, release: release}
			return resp, nil
		}
		release()
	}
	if a.IsTLSFingerprintEnabled() {
		var profiles *TLSFingerprintProfileService
		if s != nil {
			profiles = s.profiles
		}
		observeUsageIdentity(observer, a, req, "account_tls", "")
		return upstream.DoWithTLS(req, proxy, a.ID, concurrency, profiles.ResolveTLSProfile(a))
	}
	observeUsageIdentity(observer, a, req, "standard", "")
	return upstream.Do(req, proxy, a.ID, concurrency)
}

func (s *BrowserIdentityService) forwardNativeRequest(c *gin.Context, upstream HTTPUpstream, req *http.Request, proxy string, a *Account) (*http.Response, error) {
	if !BrowserIdentityEligible(a) {
		return observeHTTPUpstream(c, upstream).Do(req, proxy, a.ID, a.Concurrency)
	}
	return observeGatewayUpstream(c, func() (*http.Response, error) {
		observeWire(c, req, 0, nil)
		return s.doNativeRequest(upstream, TraceUsageConnection(c, req), proxy, a, a.Concurrency, c)
	})
}
