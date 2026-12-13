//go:build unit

package service

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestGPTSizeScopeLargeResponsesReachUpstream(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const model = "gpt-6-luna"
	text := strings.Repeat("A", 40_000_000)
	body, err := json.Marshal(map[string]any{
		"model": model, "stream": true,
		"input": []any{map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "input_text", "text": text},
		}}},
	})
	require.NoError(t, err)
	for _, mode := range []string{"api_key", "api_key_passthrough", "oauth"} {
		t.Run(mode, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(body))
			c.Request.Header.Set("Content-Type", "application/json")
			c.Request.Header.Set("Session-Id", "gpt-size-scope-fixture")
			upstream := &httpUpstreamRecorder{resp: &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"text/event-stream"}},
				Body: io.NopCloser(strings.NewReader("event: response.completed\ndata: " +
					`{"type":"response.completed","response":{"id":"resp_size_scope","status":"completed","model":"gpt-6-luna","output":[],"usage":{"input_tokens":1,"output_tokens":1}}}` + "\n\n")),
			}}
			svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
			account := &Account{
				ID: 161, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Concurrency: 1,
				Credentials: map[string]any{"api_key": "fixture-only", "base_url": "https://upstream.example.test"},
				Extra: map[string]any{
					"openai_responses_supported": true,
					"openai_passthrough":         mode == "api_key_passthrough",
					claudeRequestGzipExtraKey:    true,
					ClaudeSizeNoticeEnabledKey:   true,
				},
				Status: StatusActive, Schedulable: true,
			}
			if mode == "oauth" {
				account.Type = AccountTypeOAuth
				account.Credentials = map[string]any{"access_token": "fixture-only", "chatgpt_account_id": "fixture-account"}
			}
			result, err := svc.Forward(context.Background(), c, account, body)
			require.NoError(t, err)
			require.NotNil(t, result)
			require.Len(t, upstream.requests, 1, "large GPT input must reach its own transport")
			require.NotEqual(t, "gzip", upstream.lastReq.Header.Get("Content-Encoding"), "Claude compression must not affect GPT; existing Codex zstd remains allowed")
			require.Equal(t, model, gjson.GetBytes(upstream.lastBody, "model").String())
			require.Greater(t, len(upstream.lastBody), 40_000_000)
			require.True(t, gjson.GetBytes(upstream.lastBody, "input.0.content.0.text").String() == text, "large GPT input must remain complete")
			require.Equal(t, http.StatusOK, rec.Code)
			require.Contains(t, rec.Body.String(), "response.completed")
			require.NotContains(t, rec.Body.String(), "Claude")
		})
	}
}

func TestGPTSizeScopeClaudeCompressionAndErrorChecksSkipGPT(t *testing.T) {
	for _, model := range []string{"gpt-6-luna", "gpt-6-sol", "gpt-5.6-sol", "gpt-image-2.5-sunburst"} {
		t.Run(model, func(t *testing.T) {
			body := []byte(`{"model":"` + model + `","messages":[{"role":"user","content":"` + strings.Repeat("A", 40_000_000) + `"}]}`)
			for _, platform := range []string{PlatformOpenAI, PlatformAnthropic} {
				t.Run(platform, func(t *testing.T) {
					account := &Account{Platform: platform, Type: AccountTypeAPIKey,
						Extra: map[string]any{claudeRequestGzipExtraKey: true}}
					req := httptest.NewRequest(http.MethodPost, claudeAPIURL, bytes.NewReader(body))
					require.NoError(t, applyClaudeRequestCompression(nil, account, req, body))
					require.Empty(t, req.Header.Get("Content-Encoding"))
					require.Equal(t, int64(len(body)), req.ContentLength)
					readback, err := io.ReadAll(req.Body)
					require.NoError(t, err)
					require.True(t, bytes.Equal(body, readback))
					require.NoError(t, req.Body.Close())

					const rejection = `{"error":{"message":"Request exceeds the maximum size"}}`
					resp := &http.Response{StatusCode: http.StatusRequestEntityTooLarge,
						Body: io.NopCloser(strings.NewReader(rejection))}
					require.NoError(t, (&GatewayService{}).checkClaudeUpstreamSizeError(nil, account, resp, req, body))
					readback, err = io.ReadAll(resp.Body)
					require.NoError(t, err)
					require.Equal(t, rejection, string(readback), "GPT upstream rejection must remain available to the GPT handler")
					require.NoError(t, resp.Body.Close())
				})
			}
		})
	}
}

func TestGPTSizeScopeClaudeRecoveryDoesNotCacheOrNotify(t *testing.T) {
	for _, platform := range []string{PlatformOpenAI, PlatformAnthropic} {
		for _, protocol := range []string{"responses", "messages", "chat"} {
			t.Run(platform+"/"+protocol, func(t *testing.T) {
				svc, account, key, cache, upstream := claudeRecoveryFixture()
				account.Platform = platform
				body := bytes.Replace(claudeRecoveryBody(protocol, ""), []byte("claude-sonnet-4-5"), []byte("gpt-6-luna"), 1)
				c := claudeRecoveryContext(context.Background(), protocol)
				calls := 0
				want := &ForwardResult{Model: "gpt-6-luna"}
				result, err := svc.ForwardWithClaudeSizeRecovery(c.Request.Context(), c, key, account, body, protocol, func() (*ForwardResult, error) {
					calls++
					return want, nil
				})
				require.NoError(t, err)
				require.Same(t, want, result)
				require.Equal(t, 1, calls)
				require.Empty(t, cache.checkpoints)
				require.Empty(t, cache.rejections)
				require.Empty(t, cache.claimed)
				require.Zero(t, upstream.calls)
				require.Nil(t, GetClaudeSizeNoticeResult(c))
			})
		}
	}
}
