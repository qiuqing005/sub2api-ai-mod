//go:build unit

package service

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestGeminiResponsesStreamTerminal(t *testing.T) {
	const text = `data: {"candidates":[{"content":{"role":"model","parts":[{"text":"partial"}]}}],"usageMetadata":{"promptTokenCount":20,"candidatesTokenCount":3}}` + "\n\n"
	const failure = `{"error":{"code":503,"status":"UNAVAILABLE","message":"upstream failed"}}`
	const finish = `data: {"candidates":[{"finishReason":"STOP"}]}` + "\n\n"
	for _, tc := range []struct {
		name, wire string
		success    bool
	}{
		{"error after text", text + "data: " + failure + "\n\n" + finish, false},
		{"wrapped error", text + `data: {"response":` + failure + "}\n\n", false},
		{"error after finish", text + finish + "data: " + failure + "\n\n", false},
		{"bare error", text + failure + "\n", false},
		{"named error", text + "event: error\ndata: {\"message\":\"failed\"}\n\n", false},
		{"bare typed error", text + `{"type":"error","message":"failed"}` + "\n", false},
		{"wrapped typed error", text + `data: {"response":{"type":"error","message":"failed"}}` + "\n\n", false},
		{"failure usage", text + `data: {"error":{"code":503},"usageMetadata":{"candidatesTokenCount":45}}` + "\n\n", false},
		{"error after prelude", "data: " + failure + "\n\n", false},
		{"pseudo stream", text, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cache := &geminiResponsesStateMemoryCache{}
			up := &gemini5MDFixUpstreamStub{respond: func(_ int, _ *http.Request, _ []byte) *http.Response {
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(tc.wire))}
			}}
			svc := newGemini5MDTestService(up, cache)
			body := []byte(`{"model":"gemini-4-hydrogen","input":"hello","stream":true,"store":true}`)
			c, rec := newAntigravityCompatContext(http.MethodPost, "/v1/responses", body)
			SetOpenAIHTTPResponseOwner(c, 501, 601)
			r, err := svc.ForwardAsResponses(c.Request.Context(), c, newGemini5MDTestAccount(), body)
			require.Len(t, up.capturedBody, 1)
			out := rec.Body.String()
			require.Contains(t, out, "event: response.created")
			if strings.HasPrefix(tc.wire, text) {
				require.Contains(t, out, "partial")
			}
			cache.mu.Lock()
			defer cache.mu.Unlock()
			if tc.success {
				require.NoError(t, err)
				require.Contains(t, out, "event: response.completed")
				require.Equal(t, 1, cache.setCalls)
				return
			}
			require.Error(t, err)
			var retry *UpstreamFailoverError
			require.False(t, errors.As(err, &retry))
			require.True(t, IsResponseCommitted(c))
			require.NotContains(t, out, "response.completed")
			require.NotContains(t, out, "response.incomplete")
			require.Equal(t, 1, strings.Count(out, "event: response.failed"))
			require.Zero(t, cache.setCalls)
			var id string
			forEachOpenAISSEFrame(out, func(kind string, payload []byte) {
				switch kind {
				case "response.created":
					id = gjson.GetBytes(payload, "response.id").String()
				case "response.failed":
					require.NotEmpty(t, id)
					require.Equal(t, id, gjson.GetBytes(payload, "response.id").String())
				}
			})
			if strings.HasPrefix(tc.wire, text) {
				require.True(t, r.HasFailedDeliveryReceipt())
				require.Equal(t, 20, r.Usage.InputTokens)
				require.Equal(t, 3, r.failedDelivery.outputTokens)
				if tc.name == "failure usage" {
					require.Equal(t, 45, r.Usage.OutputTokens)
				} else {
					require.Equal(t, 3, r.Usage.OutputTokens)
				}
			}
		})
	}
}

func TestGeminiBufferedOAuthErrorDoesNotStorePartialHistory(t *testing.T) {
	const text = `data: {"response":{"candidates":[{"content":{"role":"model","parts":[{"text":"partial"}]}}]}}` + "\n\n"
	for _, failure := range []string{
		"event: error\ndata: {\"message\":\"failed\"}",
		`{"error":{"code":503,"message":"failed"}}`,
		`{"type":"error","message":"failed"}`,
		`data: {"type":"error","message":"failed"}`,
		`data: {"response":{"type":"error","message":"failed"}}`,
		`data: {"response":{"error":{"code":503}}}`,
		"",
	} {
		t.Run(failure, func(t *testing.T) {
			cache := &geminiResponsesStateMemoryCache{}
			up := &gemini5MDFixUpstreamStub{respond: func(_ int, req *http.Request, _ []byte) *http.Response {
				require.Contains(t, req.URL.Path, "streamGenerateContent")
				wire := text + failure + "\n\ndata: [DONE]\n\n"
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(wire))}
			}}
			s := newGemini5MDTestService(up, cache)
			s.tokenProvider = NewGeminiTokenProvider(nil, &fakeGeminiTokenCache{token: "local-only"}, nil)
			a := newGemini5MDTestAccount()
			a.Type = AccountTypeOAuth
			a.Credentials = map[string]any{"project_id": "qa-project"}
			body := []byte(`{"model":"gemini-4-hydrogen","input":"hello","stream":false,"store":true}`)
			c, rec := newAntigravityCompatContext(http.MethodPost, "/v1/responses", body)
			SetOpenAIHTTPResponseOwner(c, 501, 601)
			_, err := s.ForwardAsResponses(c.Request.Context(), c, a, body)
			require.Len(t, up.capturedBody, 1)
			cache.mu.Lock()
			defer cache.mu.Unlock()
			if failure == "" {
				require.NoError(t, err)
				require.Contains(t, rec.Body.String(), "partial")
				require.Equal(t, 1, cache.setCalls)
				return
			}
			require.Error(t, err)
			require.Equal(t, http.StatusBadGateway, rec.Code)
			require.NotContains(t, rec.Body.String(), "partial")
			require.Zero(t, cache.setCalls)
		})
	}
}
