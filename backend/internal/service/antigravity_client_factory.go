package service

import (
	"context"
	"fmt"
	"net/http"

	"github.com/Wei-Shaw/sub2api/internal/pkg/antigravity"
	"github.com/Wei-Shaw/sub2api/internal/pkg/browserid"
	"github.com/Wei-Shaw/sub2api/internal/pkg/proxyurl"
)

type AntigravityClientFactory struct {
	browser  *BrowserIdentityService
	upstream HTTPUpstream
	profiles *TLSFingerprintProfileService
}

func (f *AntigravityClientFactory) Acquire(ctx context.Context, account *Account) (context.Context, func(), error) {
	var browser *BrowserIdentityService
	if f != nil {
		browser = f.browser
	}
	return browser.AcquireAccount(ctx, account)
}

func (f *AntigravityClientFactory) NewForContext(ctx context.Context, account *Account, proxyURL string) (*antigravity.Client, error) {
	if browserid.Operation(ctx) != nil {
		return antigravity.NewClientWithTransport(antigravityRoundTripper(func(r *http.Request) (*http.Response, error) {
			if f != nil {
				if err := validateAntigravityBrowserHost(f.upstream, r); err != nil {
					return nil, err
				}
			}
			return antigravityBrowserRoundTrip(r)
		})), nil
	}
	return f.New(account, proxyURL)
}

func validateAntigravityBrowserHost(upstream HTTPUpstream, r *http.Request) error {
	if validator, ok := upstream.(interface{ ValidateRequestHost(*http.Request) error }); ok {
		return validator.ValidateRequestHost(r)
	}
	return nil
}

func antigravityBrowserRoundTrip(r *http.Request) (*http.Response, error) {
	lease := browserid.Operation(r.Context())
	if lease == nil {
		return nil, fmt.Errorf("Antigravity browser identity lease is missing")
	}
	r = r.Clone(r.Context())
	if lang, ok := browserid.Language(lease.Identity.Language); ok {
		r.Header.Set("Accept-Language", lang)
	}
	// Use the transport directly: preserve native protocol headers and stream
	// the body without req's browser hooks or a client-wide response timeout.
	return lease.Client.GetTransport().RoundTrip(r)
}

func NewAntigravityClientFactory(upstream HTTPUpstream, profiles *TLSFingerprintProfileService) *AntigravityClientFactory {
	return &AntigravityClientFactory{upstream: upstream, profiles: profiles}
}

type antigravityRoundTripper func(*http.Request) (*http.Response, error)

func (f antigravityRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func (f *AntigravityClientFactory) New(account *Account, proxyURL string) (*antigravity.Client, error) {
	if account == nil || !account.IsTLSFingerprintEnabled() {
		return antigravity.NewClient(proxyURL)
	}
	if f == nil || f.upstream == nil {
		return nil, fmt.Errorf("antigravity account TLS transport is unavailable")
	}
	proxyURL, _, err := proxyurl.Parse(proxyURL)
	if err != nil {
		return nil, err
	}
	profile := f.profiles.ResolveTLSProfile(account)
	accountID, concurrency := account.ID, account.Concurrency
	return antigravity.NewClientWithTransport(antigravityRoundTripper(func(r *http.Request) (*http.Response, error) {
		return f.upstream.DoWithTLS(r, proxyURL, accountID, concurrency, profile)
	})), nil
}

type antigravityAccountContextKey struct{}

func (s *AntigravityOAuthService) client(ctx context.Context, proxyURL string) (*antigravity.Client, error) {
	account, _ := ctx.Value(antigravityAccountContextKey{}).(*Account)
	return s.clients.NewForContext(ctx, account, proxyURL)
}
