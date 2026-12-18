//go:build unit

package service

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const (
	geminiEmptyShell = `{"candidates":[{"content":{"parts":[{"thoughtSignature":"s"},{"text":"  "}]}}],"usageMetadata":{"promptTokenCount":12,"cachedContentTokenCount":3}}`
	geminiThought    = `{"candidates":[{"content":{"parts":[{"text":"reasoning","thought":true}]}}],"usageMetadata":{"thoughtsTokenCount":4}}`
	geminiMalformed  = `{"candidates":[{"finishReason":"MALFORMED_FUNCTION_CALL"}]}`
	geminiLateUsage  = `{"usageMetadata":{"candidatesTokenCount":2}}`
)

func geminiOutputStream(frames ...string) *http.Response {
	var body strings.Builder
	for _, frame := range frames {
		body.WriteString("data: " + frame + "\n\n")
	}
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body.String()))}
}

func TestGeminiZeroOutputNativeObservesWholeResponse(t *testing.T) {
	for _, tc := range []struct {
		name   string
		frames []string
		code   string
		tokens int
	}{
		{"signature only", []string{geminiEmptyShell}, "EMPTY_STREAM", 0},
		{"thinking", []string{geminiEmptyShell, geminiThought}, "", 4},
		{"error after thought", []string{geminiEmptyShell, geminiThought, geminiMalformed, geminiLateUsage}, "MALFORMED_FUNCTION_CALL", 6},
		{"visible", []string{geminiEmptyShell, `{"candidates":[{"content":{"parts":[{"text":"done"}]}}]}`, geminiMalformed, geminiLateUsage}, "", 2},
		{"blocked", []string{geminiEmptyShell, `{"promptFeedback":{"blockReason":"SAFETY"}}`}, "SAFETY", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wire := "data: " + strings.Join(tc.frames, "\n\ndata: ") + "\n\n"
			svc := newGeminiSignalService("text/event-stream", wire)
			c, rec := newGeminiNativeTestContext(t)
			result, err := svc.ForwardNative(context.Background(), c, geminiSignalTestAccount(), "gemini-3.7-flash", "streamGenerateContent", true, geminiSignalTestRequest())
			require.NoError(t, err)
			require.Equal(t, wire, rec.Body.String())
			require.Equal(t, ClaudeUsage{InputTokens: 9, CacheReadInputTokens: 3, OutputTokens: tc.tokens}, result.Usage)
			if tc.code == "" {
				require.Empty(t, GetOpsStreamErrors(c))
			} else {
				require.Len(t, GetOpsStreamErrors(c), 1)
				require.Equal(t, tc.code, GetOpsStreamErrors(c)[0].Code)
			}
		})
	}
}

func TestGeminiZeroOutputAntigravityGuard(t *testing.T) {
	svc := newAntigravityCompatService(config.GatewayConfig{MaxLineSize: defaultMaxLineSize}, nil)
	for name, run := range map[string]func(*gin.Context, *http.Response) (*antigravityStreamResult, error){
		"gemini stream": func(c *gin.Context, r *http.Response) (*antigravityStreamResult, error) {
			return svc.handleGeminiStreamingResponse(c, r, time.Now())
		},
		"gemini collected": func(c *gin.Context, r *http.Response) (*antigravityStreamResult, error) {
			return svc.handleGeminiStreamToNonStreaming(c, r, time.Now())
		},
		"claude stream": func(c *gin.Context, r *http.Response) (*antigravityStreamResult, error) {
			return svc.handleClaudeStreamingResponse(c, r, time.Now(), "gemini")
		},
		"responses": func(c *gin.Context, r *http.Response) (*antigravityStreamResult, error) {
			return svc.handleResponsesStreamingFromAntigravity(c, r, time.Now(), "gemini")
		},
		"chat collected": func(c *gin.Context, r *http.Response) (*antigravityStreamResult, error) {
			return svc.handleChatCompletionsNonStreamingFromAntigravity(c, r, time.Now(), "gemini")
		},
	} {
		t.Run(name, func(t *testing.T) {
			c, rec := newAntigravityCompatContext(http.MethodPost, "/", nil)
			_, err := run(c, geminiOutputStream(geminiEmptyShell, `{"candidates":[{"finishReason":"STOP"}]}`))
			var failover *UpstreamFailoverError
			require.ErrorAs(t, err, &failover)
			require.True(t, failover.RequestScopedTransient)
			require.Equal(t, 1, failover.SameAccountRetryMax)
			require.Empty(t, rec.Body.String())

			c, _ = newAntigravityCompatContext(http.MethodPost, "/", nil)
			_, _ = c.Writer.WriteString(": ping\n\n")
			_, err = run(c, geminiOutputStream(geminiEmptyShell))
			require.NotErrorAs(t, err, &failover)

			for _, valid := range []string{
				`{"promptFeedback":{"blockReason":"SAFETY"}}`,
				`{"candidates":[{"finishReason":"SAFETY"}]}`,
				`{"candidates":[{"content":{"parts":[{"functionCall":{"name":"read","args":{}}}]}}]}`,
				`{"candidates":[{"content":{"parts":[{"inlineData":{"mimeType":"image/png","data":"aQ=="}}]}}]}`,
			} {
				c, _ = newAntigravityCompatContext(http.MethodPost, "/", nil)
				result, err := run(c, geminiOutputStream(geminiEmptyShell, valid, geminiLateUsage))
				require.NoError(t, err, valid)
				require.Equal(t, &ClaudeUsage{InputTokens: 9, CacheReadInputTokens: 3, OutputTokens: 2}, result.usage)
			}
		})
	}
}

func TestGeminiZeroOutputAfterThinkingKeepsUsage(t *testing.T) {
	svc := newAntigravityCompatService(config.GatewayConfig{MaxLineSize: defaultMaxLineSize}, nil)
	c, rec := newAntigravityCompatContext(http.MethodPost, "/", nil)
	result, err := svc.handleResponsesStreamingFromAntigravity(c, geminiOutputStream(geminiEmptyShell, geminiThought, geminiMalformed, geminiLateUsage), time.Now(), "gemini")
	require.NoError(t, err)
	require.Equal(t, &ClaudeUsage{InputTokens: 9, CacheReadInputTokens: 3, OutputTokens: 6}, result.usage)
	require.Contains(t, rec.Body.String(), "event: error")
	require.NotContains(t, rec.Body.String(), "response.completed")

	c, rec = newAntigravityCompatContext(http.MethodPost, "/", nil)
	result, err = svc.handleGeminiStreamToNonStreaming(c, geminiOutputStream(geminiEmptyShell, geminiThought,
		`{"candidates":[{"content":{"parts":[{"functionCall":{"name":"read","args":{}}}]}}]}`,
		geminiMalformed, geminiLateUsage), time.Now())
	require.NoError(t, err)
	require.Equal(t, 6, result.usage.OutputTokens)
	require.Equal(t, int64(2), gjson.Get(rec.Body.String(), "usageMetadata.candidatesTokenCount").Int())
	require.Equal(t, int64(4), gjson.Get(rec.Body.String(), "usageMetadata.thoughtsTokenCount").Int())
	require.Contains(t, rec.Body.String(), `"name":"read"`)
}
