package repository

import (
	"context"
	"net/http"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestFetchAnthropicSubscriptionUsesProfileAndAccountHeaders(t *testing.T) {
	var path, auth, agent, beta string
	srv := newLocalTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, auth, agent, beta = r.URL.Path, r.Header.Get("Authorization"), r.Header.Get("User-Agent"), r.Header.Get("anthropic-beta")
		_, _ = w.Write([]byte(`{"organization":{"rate_limit_tier":"default_claude_max_20x","subscription_expires_at":"2026-12-01T00:00:00Z"}}`))
	}))
	defer srv.Close()
	fetcher := &claudeUsageService{profileURL: srv.URL + "/api/oauth/profile", allowPrivateHosts: true}
	profile, err := fetcher.FetchSubscriptionWithOptions(context.Background(), &service.ClaudeUsageFetchOptions{AccessToken: "test-token", Fingerprint: &service.Fingerprint{UserAgent: "account-specific-agent"}})
	require.NoError(t, err)
	require.Equal(t, "/api/oauth/profile", path)
	require.Equal(t, "Bearer test-token", auth)
	require.Equal(t, "account-specific-agent", agent)
	require.Equal(t, "oauth-2025-04-20", beta)
	require.Equal(t, "MAX_20X", profile.Tier)
	require.NotNil(t, profile.ExpiresAt)
}
