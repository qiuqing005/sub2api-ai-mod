//go:build unit

package repository

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/browserid"
	"github.com/Wei-Shaw/sub2api/internal/pkg/geminicli"
	"github.com/imroc/req/v3"
	"github.com/stretchr/testify/require"
)

func TestGeminiOAuthNativeRequests(t *testing.T) {
	t.Setenv(geminicli.GeminiCLIOAuthClientSecretEnv, "local-test-only")
	cfg := &config.Config{}
	cfg.Gemini.OAuth.ClientID, cfg.Gemini.OAuth.ClientSecret = "local-client", "local-secret"
	id := browserid.Identity{PreAuthID: "pa_test", Generation: 1, TemplateID: "chrome120-win11", Revision: 1, Language: "zh-CN"}
	client, err := browserid.NewClient(id, browserid.Options{NativeAPI: true}, nil)
	require.NoError(t, err)
	lease := &browserid.Lease{Client: client, Identity: id}
	ctx := browserid.WithOperation(context.Background(), lease)
	var calls []string
	client.GetTransport().WrapRoundTripFunc(func(http.RoundTripper) req.HttpRoundTripFunc {
		return func(r *http.Request) (*http.Response, error) {
			require.Same(t, lease, browserid.Operation(r.Context()))
			require.Equal(t, http.MethodPost, r.Method)
			require.Equal(t, "zh-CN,zh;q=0.9,en;q=0.8", r.Header.Get("Accept-Language"))
			for _, key := range []string{"Cookie", "Origin", "Referer", "Sec-Fetch-Mode", "Sec-Ch-Ua", "X-Browser-Preauth"} {
				require.Empty(t, r.Header.Get(key), key)
			}
			deadline, ok := r.Context().Deadline()
			require.True(t, ok)
			body := `{}`
			if r.URL.Path == "/token" {
				require.WithinDuration(t, time.Now().Add(time.Minute), deadline, time.Second)
				require.Empty(t, r.Header.Get("Authorization"))
				require.NotContains(t, r.UserAgent(), "Mozilla")
				require.NoError(t, r.ParseForm())
				calls = append(calls, r.PostForm.Get("grant_type"))
				if r.PostForm.Get("grant_type") == "authorization_code" {
					require.Equal(t, "local-client", r.PostForm.Get("client_id"))
					require.Equal(t, "local-code", r.PostForm.Get("code"))
					require.Equal(t, "local-verifier", r.PostForm.Get("code_verifier"))
					require.Equal(t, geminicli.AIStudioOAuthRedirectURI, r.PostForm.Get("redirect_uri"))
				} else {
					require.Equal(t, geminicli.GeminiCLIOAuthClientID, r.PostForm.Get("client_id"))
					require.Equal(t, "local-refresh", r.PostForm.Get("refresh_token"))
					require.False(t, r.PostForm.Has("code"))
				}
				body = `{"access_token":"local-access","expires_in":3600}`
			} else {
				require.WithinDuration(t, time.Now().Add(30*time.Second), deadline, time.Second)
				require.Equal(t, "Bearer local-access", r.Header.Get("Authorization"))
				require.Equal(t, geminicli.GeminiCLIUserAgent, r.UserAgent())
				require.Equal(t, "application/json", r.Header.Get("Content-Type"))
				calls = append(calls, r.URL.Path)
			}
			return &http.Response{StatusCode: 200, Request: r, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
		}
	})
	// An accidental fallback must fail before any dial.
	const badProxy = "invalid://fallback.invalid"
	oauth := &geminiOAuthClient{cfg: cfg, tokenURL: "https://oauth.invalid/token"}
	assist := &geminiCliCodeAssistClient{baseURL: "https://assist.invalid"}
	info, err := oauth.ExchangeCode(ctx, "ai_studio", "local-code", "local-verifier", geminicli.AIStudioOAuthRedirectURI, badProxy)
	require.NoError(t, err)
	require.Equal(t, "local-access", info.AccessToken)
	_, err = oauth.RefreshToken(ctx, "google_one", "local-refresh", badProxy)
	require.NoError(t, err)
	_, err = assist.LoadCodeAssist(ctx, info.AccessToken, badProxy, nil)
	require.NoError(t, err)
	_, err = assist.OnboardUser(ctx, info.AccessToken, badProxy, nil)
	require.NoError(t, err)
	require.Equal(t, []string{"authorization_code", "refresh_token", "/v1internal:loadCodeAssist", "/v1internal:onboardUser"}, calls)
	require.Zero(t, client.GetClient().Timeout)
	require.Empty(t, client.Headers)
	require.Nil(t, client.GetClient().Jar)

	_, err = oauth.RefreshToken(context.Background(), "google_one", "local-refresh", badProxy)
	require.ErrorContains(t, err, "create HTTP client")
}
