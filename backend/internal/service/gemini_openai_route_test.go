package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type geminiOpenAIReplay struct {
	HTTPUpstream
	serve func(*http.Request) *http.Response
}

func (r geminiOpenAIReplay) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	return r.serve(req), nil
}

func TestGeminiCompatReplaysChatPreludeThenDeliversText(t *testing.T) {
	const body = `{"contents":[{"parts":[{"text":" ping "}]}],"generationConfig":{"maxOutputTokens":37}}`
	replay := geminiOpenAIReplay{serve: func(req *http.Request) *http.Response {
		require.Equal(t, "/v1/chat/completions", req.URL.Path)
		require.Equal(t, "Bearer offline", req.Header.Get("Authorization"))
		b, err := io.ReadAll(req.Body)
		require.NoError(t, err)
		require.Equal(t, " ping ", gjson.GetBytes(b, "messages.0.content").String())
		require.Equal(t, int64(37), gjson.GetBytes(b, "max_tokens").Int())
		stream := "event: error\ndata: {\"error\":{\"message\":\"relay warming up\"}}\n\n" +
			"data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"pong\"}}]}\n\n" +
			"data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n" +
			"data: {\"choices\":[],\"usage\":{\"prompt_tokens\":9,\"completion_tokens\":2,\"total_tokens\":11}}\n\n" +
			"data: [DONE]\n\n"
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(stream))}
	}}
	s := GeminiMessagesCompatService{cfg: &config.Config{}, httpUpstream: replay}
	key := &Account{ID: 18, Platform: PlatformGemini, Type: AccountTypeAPIKey, Credentials: map[string]any{
		"api_key": "offline", "base_url": "https://relay.example.invalid/v1", "api_protocol": APIProtocolChatCompletions,
	}}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/models/test:streamGenerateContent", nil)
	res, err := s.ForwardNative(context.Background(), c, key, "test", "streamGenerateContent", true, []byte(body))
	require.NoError(t, err)
	require.NotNil(t, res.FirstTokenMs)
	require.Equal(t, 2, res.Usage.OutputTokens)
	require.Contains(t, w.Body.String(), `"text":"pong"`)
	require.NotContains(t, w.Body.String(), `"error"`)
	require.Equal(t, 1, strings.Count(w.Body.String(), `"finishReason":"STOP"`))
}

func replayGemini(t *testing.T, protocol, wire string, stream bool, body string, check func(*http.Request), models ...string) (*httptest.ResponseRecorder, *ForwardResult, error) {
	t.Helper()
	s := GeminiMessagesCompatService{cfg: &config.Config{}, httpUpstream: geminiOpenAIReplay{serve: func(r *http.Request) *http.Response {
		if check != nil {
			check(r)
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(wire))}
	}}}
	k := &Account{ID: 2, Platform: PlatformGemini, Type: AccountTypeAPIKey, Credentials: map[string]any{
		"api_protocol": protocol, "base_url": "https://relay.example.invalid/v1", "api_key": "offline",
	}}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/", nil)
	action := "generateContent"
	if stream {
		action = "streamGenerateContent"
	}
	model := "model"
	if len(models) > 0 {
		model = models[0]
	}
	res, err := s.ForwardNative(c.Request.Context(), c, k, model, action, stream, []byte(body))
	return w, res, err
}

const geminiReplayInput = `{"contents":[{"parts":[{"text":"ping"}]}]}`

func TestGeminiCompatAuthenticationFailureLeavesResponseUncommittedForFailover(t *testing.T) {
	s := GeminiMessagesCompatService{cfg: &config.Config{}, httpUpstream: geminiOpenAIReplay{serve: func(*http.Request) *http.Response {
		return &http.Response{StatusCode: 401, Header: http.Header{"X-Request-Id": []string{"test-upstream"}}, Body: io.NopCloser(strings.NewReader(`{"error":{"message":"invalid credential"}}`))}
	}}}
	k := &Account{ID: 12, Platform: PlatformGemini, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_protocol": APIProtocolChatCompletions, "api_key": "offline", "base_url": "https://relay.example.invalid"}}
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/", nil)
	_, err := s.ForwardNative(c.Request.Context(), c, k, "model", "streamGenerateContent", true, []byte(geminiReplayInput))
	var fail *UpstreamFailoverError
	require.ErrorAs(t, err, &fail)
	require.Equal(t, 401, fail.StatusCode)
	require.False(t, c.Writer.Written())
}

func TestGeminiCompatCancellationClosesStalledStream(t *testing.T) {
	reader, writer := io.Pipe()
	defer writer.Close()
	started := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := GeminiMessagesCompatService{cfg: &config.Config{}, httpUpstream: geminiOpenAIReplay{serve: func(*http.Request) *http.Response {
		close(started)
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: reader}
	}}}
	key := &Account{ID: 4, Platform: PlatformGemini, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_protocol": APIProtocolResponses, "api_key": "offline", "base_url": "https://relay.example.invalid"}}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/", nil).WithContext(ctx)
	done := make(chan error, 1)
	go func() {
		_, err := s.ForwardNative(ctx, c, key, "m", "streamGenerateContent", true, []byte(geminiReplayInput))
		done <- err
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("upstream was not reached")
	}
	cancel()
	select {
	case err := <-done:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(time.Second):
		t.Fatal("blocked stream read survived cancellation")
	}
	require.Empty(t, w.Body.String())
}

func TestGeminiCompatBufferedToolConversation(t *testing.T) {
	input := `{"contents":[{"role":"model","parts":[{"functionCall":{"id":"c1","name":"clock","args":{"city":"Berlin"}}}]},{"role":"user","parts":[{"functionResponse":{"id":"c1","name":"clock","response":{"local":"12:01"}}}]}]}`
	wire := `{"choices":[{"message":{"content":null,"tool_calls":[{"id":"c2","type":"function","function":{"name":"calendar","arguments":"{\"year\":2026}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":40,"completion_tokens":8,"prompt_tokens_details":{"cached_tokens":10}}}`
	w, res, err := replayGemini(t, APIProtocolChatCompletions, wire, false, input, func(r *http.Request) {
		p, e := io.ReadAll(r.Body)
		require.NoError(t, e)
		require.Equal(t, "clock", gjson.GetBytes(p, "messages.0.tool_calls.0.function.name").String())
		require.Equal(t, "c1", gjson.GetBytes(p, "messages.1.tool_call_id").String())
		require.Equal(t, `{"local":"12:01"}`, gjson.GetBytes(p, "messages.1.content").String())
	})
	require.NoError(t, err)
	require.Equal(t, int64(2026), gjson.Get(w.Body.String(), "candidates.0.content.parts.0.functionCall.args.year").Int())
	require.Equal(t, 30, res.Usage.InputTokens)
	require.Equal(t, 10, res.Usage.CacheReadInputTokens)
}

func TestGeminiCompatExplicitProtocolOnly(t *testing.T) {
	for _, protocol := range []string{"", "adaptive"} {
		w, _, err := replayGemini(t, protocol, `{"candidates":[{"content":{"parts":[{"text":"native"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":4,"candidatesTokenCount":1}}`, false, geminiReplayInput, func(r *http.Request) {
			require.Contains(t, r.URL.Path, "/v1beta/models/model:generateContent")
			require.Equal(t, "offline", r.Header.Get("x-goog-api-key"))
			require.Empty(t, r.Header.Get("Authorization"))
		})
		require.NoError(t, err)
		require.Contains(t, w.Body.String(), `"native"`)
	}
}

func TestGeminiCompatUnsupportedSettingsNeverReachUpstream(t *testing.T) {
	for _, body := range []string{
		`{"contents":[{"parts":[{"text":"ping"}]}],"safetySettings":[{"category":"test"}]}`,
		`{"contents":[{"parts":[{"text":"ping"}]}],"tools":[{"googleSearch":{}}]}`,
		`{"contents":[{"parts":[{"functionResponse":{"name":"absent","response":{}}}]}]}`,
	} {
		w, _, err := replayGemini(t, APIProtocolResponses, "", true, body, func(*http.Request) { t.Fatal("unsupported input reached upstream") })
		require.Error(t, err)
		require.Equal(t, 400, w.Code)
	}
}

func TestGeminiCompatRejectsBadArgumentsAndEmptyBufferedData(t *testing.T) {
	for _, resp := range []string{
		`{"choices":[{"message":{"content":""},"finish_reason":"stop"}],"usage":{"prompt_tokens":1}}`,
		`{"choices":[{"message":{"tool_calls":[{"function":{"name":"f","arguments":"["}}]}}],"usage":{"prompt_tokens":2}}`,
		`{"choices":[{"message":{"content":"answer"}}]}`,
		`{"choices":[{"message":{"content":"answer"}}],"error":{"message":"failed"},"usage":{"prompt_tokens":1}}`,
	} {
		w, _, err := replayGemini(t, APIProtocolChatCompletions, resp, false, geminiReplayInput, nil)
		require.Error(t, err)
		require.GreaterOrEqual(t, w.Code, 400)
		require.NotContains(t, w.Body.String(), `"finishReason"`)
	}
}

func TestGeminiCompatResponsesToolOrder(t *testing.T) {
	wire := "event: error\ndata: {\"error\":{\"message\":\"relay pending\"}}\n\n" +
		"event: response.output_text.delta\ndata: {\"delta\":\"before\"}\n\n" +
		"event: response.output_item.added\ndata: {\"output_index\":1,\"item\":{\"type\":\"function_call\",\"name\":\"clock\",\"call_id\":\"req1\"}}\n\n" +
		"event: response.function_call_arguments.delta\ndata: {\"output_index\":1,\"delta\":\"{\\\"offset\\\":\"}\n\n" +
		"event: response.output_text.delta\ndata: {\"delta\":\"after\"}\n\n" +
		"event: response.function_call_arguments.delta\ndata: {\"output_index\":1,\"delta\":\"7}\"}\n\n" +
		"event: response.completed\ndata: {\"response\":{\"status\":\"completed\",\"usage\":{\"input_tokens\":5,\"output_tokens\":3}}}\n\n"
	input := `{"contents":[{"parts":[{"text":"clock?"}]}],"tools":[{"functionDeclarations":[{"name":"clock","parameters":{"type":"object"}}]}]}`
	w, res, err := replayGemini(t, APIProtocolResponses, wire, true, input, func(r *http.Request) {
		require.Equal(t, "/v1/responses", r.URL.Path)
		p, e := io.ReadAll(r.Body)
		require.NoError(t, e)
		require.Equal(t, "clock", gjson.GetBytes(p, "tools.0.name").String())
	})
	require.NoError(t, err)
	s := w.Body.String()
	parts := []string{`"text":"before"`, `"functionCall"`, `"text":"after"`, `"finishReason"`}
	for _, p := range parts {
		i := strings.Index(s, p)
		require.NotEqual(t, -1, i, "%s missing in %s", p, s)
		s = s[i+len(p):]
	}
	require.Contains(t, w.Body.String(), `"offset":7`)
	require.Equal(t, 3, res.Usage.OutputTokens)
}

func TestGeminiCompatCannotSynthesizeCompletedAnswer(t *testing.T) {
	for _, tc := range []struct {
		protocol, wire string
		delivered      bool
	}{
		{APIProtocolResponses, "data: [DONE]\n\n", false},
		{APIProtocolChatCompletions, "data: [DONE]\n\n", false},
		{APIProtocolResponses, "event: response.failed\ndata: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":2}}}\n\n", false},
		{APIProtocolChatCompletions, "data: {\"choices\":[{\"delta\":{\"content\":\"partial\"}}]}\n\nevent: error\ndata: {\"error\":{\"message\":\"failed\"}}\n\ndata: [DONE]\n\n", true},
	} {
		w, _, err := replayGemini(t, tc.protocol, tc.wire, true, geminiReplayInput, nil)
		require.Error(t, err)
		require.Equal(t, 1, strings.Count(w.Body.String(), `"error":`))
		require.NotContains(t, w.Body.String(), `"finishReason":"STOP"`)
		if !tc.delivered {
			require.GreaterOrEqual(t, w.Code, 400)
		} else {
			require.Contains(t, w.Body.String(), `"text":"partial"`)
		}
	}
}
