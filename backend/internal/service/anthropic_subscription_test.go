package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type subscriptionFetcherStub struct {
	ClaudeUsageFetcher
	value    *AnthropicSubscription
	err      error
	calls    int
	options  *ClaudeUsageFetchOptions
	deadline time.Time
}

func (f *subscriptionFetcherStub) FetchSubscriptionWithOptions(ctx context.Context, opts *ClaudeUsageFetchOptions) (*AnthropicSubscription, error) {
	f.calls++
	f.options = opts
	f.deadline, _ = ctx.Deadline()
	return f.value, f.err
}

func TestAnthropicSubscriptionCacheBindsIdentityAndPreservesLastKnownOnFailure(t *testing.T) {
	account := &Account{ID: 7, Platform: PlatformAnthropic, Type: AccountTypeOAuth, Credentials: map[string]any{"access_token": "fixture-access", "refresh_token": "fixture-refresh"}, Extra: map[string]any{}}
	repo := &quotaAccountStub{extra: account.Extra}
	fetcher := &subscriptionFetcherStub{value: &AnthropicSubscription{Tier: "MAX_20X", ObservedAt: time.Now().UTC()}}
	svc := &AccountUsageService{cache: NewUsageCache(), usageFetcher: fetcher, accountRepo: repo}
	usage := &UsageInfo{}
	svc.addAnthropicSubscription(context.Background(), account, usage, true)
	require.Equal(t, "MAX_20X", usage.AnthropicSubscription.Tier)
	require.Equal(t, "fixture-access", fetcher.options.AccessToken)
	require.WithinDuration(t, time.Now().Add(5*time.Second), fetcher.deadline, time.Second)
	require.Equal(t, 1, repo.updates)
	svc.addAnthropicSubscription(context.Background(), account, usage, true)
	require.Equal(t, 1, fetcher.calls, "active refresh must still honor the profile cache")

	svc.cache.subscriptionCache.Delete(account.ID)
	svc.addAnthropicSubscription(context.Background(), account, usage, false)
	require.Equal(t, 1, fetcher.calls, "fresh persisted metadata survives process cache loss")
	fetcher.err = errors.New("profile unavailable")
	fetcher.value = nil
	svc.addAnthropicSubscription(context.Background(), account, usage, true)
	require.Equal(t, "MAX_20X", usage.AnthropicSubscription.Tier, "same identity keeps last known metadata on failure")
	svc.addAnthropicSubscription(context.Background(), account, usage, true)
	require.Equal(t, 2, fetcher.calls, "profile failure has a backoff")

	account.Credentials["refresh_token"] = "replaced-identity"
	svc.addAnthropicSubscription(context.Background(), account, usage, false)
	require.Equal(t, 3, fetcher.calls, "credential change invalidates cache and saved metadata")
	require.Nil(t, usage.AnthropicSubscription, "never show the previous account's tier after credential replacement")
	require.Equal(t, 1, repo.updates, "failed fetches do not overwrite stored metadata")
}

func TestParseAnthropicSubscription(t *testing.T) {
	for _, tc := range []struct{ name, body, tier, expiry string }{
		{"max20", `{"organization":{"organization_type":"claude_max","rate_limit_tier":"default_claude_max_20x"}}`, "MAX_20X", ""},
		{"max5", `{"organization":{"rate_limit_tier":"default_claude_max_5x"}}`, "MAX_5X", ""},
		{"pro", `{"account":{"has_claude_pro":true}}`, "PRO", ""},
		{"team", `{"organization":{"organization_type":"claude_team"}}`, "TEAM", ""},
		{"enterprise", `{"organization":{"organization_type":"claude_enterprise"}}`, "ENTERPRISE", ""},
		{"no invented free tier", `{"account":{"has_claude_pro":false},"organization":{}}`, "", ""},
		{"explicit expiry", `{"organization":{"subscription_type":"pro","subscription_expires_at":"2026-11-20T00:00:00Z"}}`, "PRO", "2026-11-20T00:00:00Z"},
		{"nested expiry", `{"organization":{"subscription":{"type":"max","expires_at":"2026-12-01T00:00:00Z"}}}`, "MAX", "2026-12-01T00:00:00Z"},
		{"not token or billing dates", `{"expires_at":"2026-12-01T00:00:00Z","organization":{"rate_limit_tier":"default_claude_pro","current_period_end":"2026-12-01T00:00:00Z","subscription":{"current_period_end":"2026-12-01T00:00:00Z"}}}`, "PRO", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, err := ParseAnthropicSubscription([]byte(tc.body))
			require.NoError(t, err)
			require.Equal(t, tc.tier, result.Tier)
			if tc.expiry == "" {
				require.Nil(t, result.ExpiresAt)
			} else {
				require.Equal(t, tc.expiry, result.ExpiresAt.Format("2006-01-02T15:04:05Z07:00"))
			}
		})
	}
}
