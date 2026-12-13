//go:build unit

package service

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestAntigravityAccountTestForwardsTextPromptWithUsableBudget(t *testing.T) {
	for _, model := range []string{"gemini-3.8-flash", "gemini-3.8-flash-high", "claude-sonnet-4-6"} {
		t.Run(model, func(t *testing.T) {
			const prompt = "Calculate 137 + 286. Reply with TOKEN=fixture;SUM=<result>."
			upstream := &queuedHTTPUpstreamStub{responses: []*http.Response{{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader("data: {\"response\":{\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"TOKEN=fixture;SUM=423\"}]},\"finishReason\":\"STOP\"}]}}\n\n")),
			}}}
			svc := &AccountTestService{antigravityGatewayService: &AntigravityGatewayService{
				tokenProvider: &AntigravityTokenProvider{}, httpUpstream: upstream,
			}}
			writer := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(writer)
			c.Request = httptest.NewRequest(http.MethodPost, "/test", nil)
			err := svc.testAntigravityAccountConnection(c, newAntigravityCompatAccount(AccountTypeOAuth), model, prompt)
			require.NoError(t, err)
			require.Len(t, upstream.requestBodies, 1)
			body := upstream.requestBodies[0]
			require.Equal(t, prompt, gjson.GetBytes(body, "request.contents.0.parts.0.text").String(), "The real upstream must receive the submitted prompt")
			require.GreaterOrEqual(t, gjson.GetBytes(body, "request.generationConfig.maxOutputTokens").Int(), int64(1024), "One output token can end a thinking model without any visible reply")
			require.Contains(t, writer.Body.String(), `"text":"TOKEN=fixture;SUM=423"`)
			require.Contains(t, writer.Body.String(), `"type":"test_complete","success":true`)
		})
	}
}

func TestAntigravityAccountTestRejectsEmptyOrThoughtOnlyReply(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{"no_output", "data: {\"response\":{\"candidates\":[{\"finishReason\":\"MAX_TOKENS\"}],\"usageMetadata\":{\"thoughtsTokenCount\":1}}}\n\n"},
		{"thought_only", "data: {\"response\":{\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"Let me calculate\",\"thought\":true}]},\"finishReason\":\"MAX_TOKENS\"}]}}\n\n"},
		{"whitespace", "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"  \"}]},\"finishReason\":\"STOP\"}]}\n\n"},
		{"blocked", "data: {\"response\":{\"promptFeedback\":{\"blockReason\":\"SAFETY\"}}}\n\n"},
		{"error_in_stream", "data: {\"error\":{\"code\":429,\"message\":\"Quota exhausted\",\"status\":\"RESOURCE_EXHAUSTED\"}}\n\n"},
		{"empty_stream", ": ping\n\ndata: [DONE]\n\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			upstream := &queuedHTTPUpstreamStub{responses: []*http.Response{{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(tc.body))}}}
			svc := &AccountTestService{antigravityGatewayService: &AntigravityGatewayService{tokenProvider: &AntigravityTokenProvider{}, httpUpstream: upstream}}
			writer := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(writer)
			c.Request = httptest.NewRequest(http.MethodPost, "/test", nil)
			err := svc.testAntigravityAccountConnection(c, newAntigravityCompatAccount(AccountTypeOAuth), "gemini-3.8-flash", "Reply OK.")
			require.Error(t, err, "HTTP 200 alone is not a successful model response")
			require.Contains(t, writer.Body.String(), `"type":"error"`)
			require.NotContains(t, writer.Body.String(), `"success":true`)
			require.NotContains(t, writer.Body.String(), "Let me calculate", "Thoughts must not masquerade as the visible answer")
			if tc.name == "no_output" || tc.name == "thought_only" {
				require.ErrorContains(t, err, "MAX_TOKENS")
			}
		})
	}
}

func TestAntigravityAccountTestAcceptsVisibleReplyFormats(t *testing.T) {
	for name, body := range map[string]string{
		"sse":  "data: {\"response\":{\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"private thought\",\"thought\":true}]}}]}}\n\ndata: {\"response\":{\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"423\"}]},\"finishReason\":\"STOP\"}]}}\n\n",
		"json": "{\n  \"candidates\": [{\"content\":{\"parts\":[{\"text\":\"423\"}]},\"finishReason\":\"STOP\"}]\n}",
	} {
		t.Run(name, func(t *testing.T) {
			upstream := &queuedHTTPUpstreamStub{responses: []*http.Response{{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}}}
			svc := &AntigravityGatewayService{tokenProvider: &AntigravityTokenProvider{}, httpUpstream: upstream}
			result, err := svc.TestConnectionWithPrompt(t.Context(), newAntigravityCompatAccount(AccountTypeOAuth), "gemini-3.8-flash", "Calculate 137 + 286.")
			require.NoError(t, err)
			require.Equal(t, "423", result.Text)
		})
	}
}

func TestAntigravityDefaultTextProbeRequestsAnAnswer(t *testing.T) {
	raw, err := (&AntigravityGatewayService{}).buildGeminiTestRequestWithPrompt("project-test", "gemini-3.8-flash", " \n ")
	require.NoError(t, err)
	require.True(t, json.Valid(raw))
	require.Contains(t, gjson.GetBytes(raw, "request.contents.0.parts.0.text").String(), "OK")
}
