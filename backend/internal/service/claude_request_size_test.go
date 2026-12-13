package service

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestClaudeUpstreamSizeClassification(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		kind   string
	}{
		{"html 413", 413, "<html>Request Entity Too Large</html>", "wire_bytes"},
		{"decoded bytes", 400, `{"error":{"type":"invalid_request_error","message":"too many total text bytes: 41942894 > 32000000"}}`, "text_bytes"},
		{"context tokens", 400, `{"error":{"message":"prompt is too long: 210000 tokens > 200000 maximum"}}`, "context"},
		{"context code", 400, `{"error":{"code":"context_length_exceeded","message":"context rejected"}}`, "context"},
		{"wire type", 400, `{"error":{"type":"request_too_large"}}`, "wire_bytes"},
		{"token budget option", 400, `{"error":{"message":"max_tokens must be greater than thinking.budget_tokens"}}`, ""},
		{"signature", 400, `{"error":{"message":"Invalid signature in thinking block"}}`, ""},
		{"prompt fragment", 400, `{"error":{"message":"invalid field","input":"too many total text bytes: 41942894 > 32000000"}}`, ""},
		{"invalid byte values", 400, `{"error":{"message":"too many total text bytes: 1 > 32000000"}}`, ""},
		{"overflow values", 400, `{"error":{"message":"too many total text bytes: 9999999999999999999999999 > 32000000"}}`, ""},
		{"auth", 403, `{"error":{"type":"request_too_large"}}`, ""},
		{"output incomplete", 200, `{"error":{"type":"context_length_exceeded"}}`, ""},
		{"malformed", 400, `{"error":{"message":"too many total text bytes: 41942894 > 32000000"}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := classifyClaudeUpstreamSizeError(tc.status, []byte(tc.body))
			if tc.kind == "" {
				require.Nil(t, err)
				return
			}
			require.NotNil(t, err)
			require.Equal(t, tc.kind, err.Kind)
			require.Equal(t, tc.status, err.UpstreamStatus)
			require.NotContains(t, err.Error(), "not sent upstream")
			if tc.kind == "text_bytes" {
				require.Equal(t, int64(41942894), err.TextBytesAtLeast)
				require.Equal(t, int64(32000000), err.LimitBytes)
			}
		})
	}
}

func TestClaudeSizeCheckPreservesUnclassifiedBodyAndModelScope(t *testing.T) {
	for _, model := range []string{"claude-opus-5-5", "glm-5"} {
		body := `{"error":{"type":"invalid_request_error","message":"invalid field"}}`
		resp := &http.Response{StatusCode: 400, Body: io.NopCloser(strings.NewReader(body))}
		decoded := []byte(`{"model":"` + model + `"}`)
		req := httptest.NewRequest(http.MethodPost, "https://api.anthropic.com/v1/messages", bytes.NewReader(decoded))
		err := (&GatewayService{}).checkClaudeUpstreamSizeError(nil, &Account{Platform: PlatformAnthropic}, resp, req, decoded)
		require.NoError(t, err)
		readback, readErr := io.ReadAll(resp.Body)
		require.NoError(t, readErr)
		require.Equal(t, body, string(readback))
		require.NoError(t, resp.Body.Close())
		if model == "glm-5" {
			resp = &http.Response{StatusCode: 413, Body: io.NopCloser(strings.NewReader(body))}
			require.NoError(t, (&GatewayService{}).checkClaudeUpstreamSizeError(nil, &Account{Platform: PlatformAnthropic}, resp, req, decoded))
		}
	}
}

func TestClaudeSizeCheckStoresOnlyMetadata(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	decoded := []byte(`{"model":"claude-opus-5-5","secret":"private input"}`)
	req := httptest.NewRequest(http.MethodPost, "https://api.anthropic.com/v1/messages?key=private", bytes.NewReader(decoded))
	resp := &http.Response{StatusCode: 413, Header: http.Header{"Request-Id": []string{"request-id-fixture"}},
		Body: io.NopCloser(strings.NewReader(`{"error":{"message":"private upstream echoed input"}}`))}
	err := (&GatewayService{}).checkClaudeUpstreamSizeError(c, &Account{Platform: PlatformAnthropic}, resp, req, decoded)
	require.Error(t, err)
	value, _ := c.Get(OpsUpstreamErrorsKey)
	events := value.([]*OpsUpstreamErrorEvent)
	require.Len(t, events, 1)
	require.Equal(t, "request-id-fixture", events[0].UpstreamRequestID)
	require.Equal(t, "https://api.anthropic.com/v1/messages", events[0].UpstreamURL)
	require.NotContains(t, events[0].Detail+events[0].Message, "private")
	require.Empty(t, events[0].UpstreamResponseBody)
	require.Contains(t, events[0].Detail, "raw_bytes=")
}
