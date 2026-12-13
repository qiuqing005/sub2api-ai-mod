//go:build unit

package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// These regression diagnostics use synthetic bodies and never call a real upstream.
func TestDiagnoseClaudeContextToolHistory(t *testing.T) {
	for _, rounds := range []int{1, 5, 20} {
		t.Run(fmt.Sprint(rounds), func(t *testing.T) {
			input := []any{map[string]any{"role": "user", "content": "Inspect fixture output."}}
			output := strings.Repeat("fixture ", 5000)
			for i := 0; i < rounds; i++ {
				id := fmt.Sprintf("call_fixture_%d", i)
				input = append(input,
					map[string]any{"type": "function_call", "call_id": id, "name": "fixture", "arguments": map[string]any{"index": i}},
					map[string]any{"type": "function_call_output", "call_id": id, "output": output})
			}
			body, err := json.Marshal(map[string]any{"model": "claude-opus-5-5", "stream": true, "input": input,
				"tools": []any{map[string]any{"type": "function", "name": "fixture", "parameters": map[string]any{"type": "object"}}}})
			require.NoError(t, err)
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(string(body)))
			upstream := &outputBudgetAnthropicUpstream{}
			svc := &GatewayService{cfg: &config.Config{}, httpUpstream: upstream}
			account := &Account{ID: 503, Platform: PlatformAnthropic, Type: AccountTypeOAuth, Concurrency: 1,
				Credentials: map[string]any{"access_token": "fixture-token"}}
			_, err = svc.ForwardAsResponses(context.Background(), c, account, body, nil)
			require.NoError(t, err)
			calls, results, resultBytes := 0, 0, 0
			for _, msg := range gjson.GetBytes(upstream.lastBody, "messages").Array() {
				for _, block := range msg.Get("content").Array() {
					switch block.Get("type").String() {
					case "tool_use":
						calls++
					case "tool_result":
						results++
						resultBytes += len(block.Get("content").String())
					}
				}
			}
			require.Equal(t, rounds, calls)
			require.Equal(t, rounds, results)
			require.Equal(t, rounds*len(output), resultBytes)
			t.Logf("rounds=%d input_bytes=%d upstream_bytes=%d tool_result_bytes=%d", rounds, len(body), len(upstream.lastBody), resultBytes)
		})
	}
}

type contextDiagnosticUpstream struct{ stopReason string }

func (u *contextDiagnosticUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	_, _ = io.Copy(io.Discard, req.Body)
	_ = req.Body.Close()
	// Token buckets match an observed completed request; the search blocks are synthetic.
	events := []string{
		`{"type":"message_start","message":{"id":"msg_context_fixture","type":"message","role":"assistant","model":"claude-opus-5-5","content":[],"usage":{"input_tokens":53226,"cache_read_input_tokens":30482}}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"server_tool_use","id":"srvtoolu_fixture","name":"web_search","input":{"query":"fixture"}}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"content_block_start","index":1,"content_block":{"type":"web_search_tool_result","tool_use_id":"srvtoolu_fixture","content":[]}}`,
		`{"type":"content_block_stop","index":1}`,
		`{"type":"content_block_start","index":2,"content_block":{"type":"text","text":""}}`,
		`{"type":"content_block_delta","index":2,"delta":{"type":"text_delta","text":"fixture answer"}}`,
		`{"type":"content_block_stop","index":2}`,
		fmt.Sprintf(`{"type":"message_delta","delta":{"stop_reason":%q},"usage":{"input_tokens":55766,"cache_creation_input_tokens":116217,"cache_read_input_tokens":136856,"output_tokens":13144,"server_tool_use":{"web_search_requests":2}}}`, u.stopReason),
		`{"type":"message_stop"}`,
	}
	payload := ""
	for _, event := range events {
		payload += "event: " + gjson.Get(event, "type").String() + "\ndata: " + event + "\n\n"
	}
	return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(payload))}, nil
}

func (u *contextDiagnosticUpstream) DoWithTLS(req *http.Request, proxy string, id int64, concurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxy, id, concurrency)
}

func runClaudeContextDiagnostic(t *testing.T, stopReason string, stream bool) string {
	t.Helper()
	body := fmt.Sprintf(`{"model":"claude-opus-5-5","stream":%t,"input":"Read fixture.","tools":[{"type":"web_search"}]}`, stream)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(body))
	svc := &GatewayService{cfg: &config.Config{}, httpUpstream: &contextDiagnosticUpstream{stopReason: stopReason}}
	account := &Account{ID: 504, Platform: PlatformAnthropic, Type: AccountTypeOAuth, Concurrency: 1,
		Credentials: map[string]any{"access_token": "fixture-token"}}
	result, err := svc.ForwardAsResponses(context.Background(), c, account, []byte(body), nil)
	require.NoError(t, err)
	require.Equal(t, 200, rec.Code)
	require.Equal(t, 308839, result.Usage.InputTokens+result.Usage.CacheCreationInputTokens+result.Usage.CacheReadInputTokens)
	t.Logf("final_input=308839 output=13144 total=321983 client_window=250000 window_percent=128.79")
	return rec.Body.String()
}

func TestDiagnoseClaudeServerToolEvents(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			body := runClaudeContextDiagnostic(t, "end_turn", stream)
			require.Contains(t, body, `"web_search_call"`, "native search execution is otherwise invisible to the Responses client")
		})
	}
}

func TestDiagnoseClaudeContextWindowStop(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			body := runClaudeContextDiagnostic(t, "model_context_window_exceeded", stream)
			require.Contains(t, body, `"status":"incomplete"`, "context exhaustion must not be reported as completed")
		})
	}
}

const claudeDiagnosticInitialUsage = "event: message_start\ndata: " +
	`{"type":"message_start","message":{"id":"msg_stall_fixture","type":"message","role":"assistant","model":"claude-opus-5-5","content":[],"usage":{"input_tokens":30335,"cache_read_input_tokens":30482,"output_tokens":8}}}` + "\n\n"

const claudeDiagnosticText = "event: content_block_start\ndata: " +
	`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}` + "\n\n" +
	"event: content_block_delta\ndata: " +
	`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"fixture answer"}}` + "\n\n"

type claudeDiagnosticReadError struct{ err error }

func (r claudeDiagnosticReadError) Read([]byte) (int, error) { return 0, r.err }

func runClaudeStreamDiagnostic(t *testing.T, body io.Reader, writer http.ResponseWriter) (*ForwardResult, error) {
	t.Helper()
	c, _ := gin.CreateTestContext(writer)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	svc := &GatewayService{cfg: &config.Config{}}
	resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(body)}
	return svc.handleResponsesStreamingResponse(resp, c, "claude-opus-5-5", "claude-opus-5-5", nil,
		time.Now(), apicompat.ResponsesClientToolMapping{})
}

func TestDiagnoseClaudeInterruptedStream(t *testing.T) {
	for _, tc := range []struct {
		name   string
		suffix string
		err    error
	}{
		{name: "eof_without_message_stop", err: io.EOF},
		{name: "unexpected_eof", err: io.ErrUnexpectedEOF},
		{name: "upstream_canceled", err: context.Canceled},
		{name: "sse_error", suffix: "event: error\ndata: " +
			`{"type":"error","error":{"type":"overloaded_error","message":"fixture failure"}}` + "\n\n", err: io.EOF},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			body := io.MultiReader(strings.NewReader(claudeDiagnosticInitialUsage+claudeDiagnosticText+tc.suffix),
				claudeDiagnosticReadError{err: tc.err})
			result, err := runClaudeStreamDiagnostic(t, body, rec)
			if tc.name == "sse_error" {
				var sseErr *sseStreamErrorEventError
				require.ErrorAs(t, err, &sseErr)
				require.Nil(t, result, "upstream error events are not billed")
				require.Contains(t, rec.Body.String(), "event: response.failed")
				require.NotContains(t, rec.Body.String(), "event: response.completed")
				return
			}
			require.NotNil(t, result)
			t.Logf("output_tokens=%d client_disconnect=%t completed=%t err=%v", result.Usage.OutputTokens,
				result.ClientDisconnect, strings.Contains(rec.Body.String(), "event: response.completed"), err)
			assert.Error(t, err, "a truncated stream must not return a successful forwarding result")
			assert.False(t, strings.Contains(rec.Body.String(), "event: response.completed"),
				"missing final usage must not be converted into a completed response")
		})
	}
}

type claudeDiagnosticDisconnectedWriter struct{ *httptest.ResponseRecorder }

func (w *claudeDiagnosticDisconnectedWriter) Write(p []byte) (int, error) {
	if strings.Contains(string(p), "event: response.output_text.delta") {
		return 0, errors.New("fixture downstream disconnected")
	}
	return w.ResponseRecorder.Write(p)
}

func TestDiagnoseClaudeDownstreamDisconnect(t *testing.T) {
	w := &claudeDiagnosticDisconnectedWriter{ResponseRecorder: httptest.NewRecorder()}
	result, err := runClaudeStreamDiagnostic(t, strings.NewReader(claudeDiagnosticInitialUsage+claudeDiagnosticText), w)
	require.NotNil(t, result)
	t.Logf("output_tokens=%d client_disconnect=%t err=%v screenshot_tps=%.4f",
		result.Usage.OutputTokens, result.ClientDisconnect, err, float64(result.Usage.OutputTokens)*1000/(596215-983))
	assert.True(t, result.ClientDisconnect, "the disconnect must be visible to usage logging and TPS validity checks")
}

func TestDiagnoseClaudeFirstTokenWithoutOutput(t *testing.T) {
	for name, payload := range map[string]string{
		"message_start_only": claudeDiagnosticInitialUsage,
		"ping_only":          "event: ping\ndata: {\"type\":\"ping\"}\n\n",
	} {
		t.Run(name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			result, err := runClaudeStreamDiagnostic(t, strings.NewReader(payload), rec)
			if name == "ping_only" {
				require.ErrorIs(t, err, errResponsesMissingTerminal)
				require.Nil(t, result, "heartbeats without usage must not produce a billable result")
				return
			}
			require.NotNil(t, result)
			t.Logf("first_token_recorded=%t output_tokens=%d err=%v", result.FirstTokenMs != nil, result.Usage.OutputTokens, err)
			assert.Nil(t, result.FirstTokenMs, "metadata and ping alone are not generated output")
		})
	}
}

func TestDiagnoseClaudeResponsesIdleTimeout(t *testing.T) {
	reader, writer := io.Pipe()
	defer reader.Close()
	defer writer.Close()
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	svc := &GatewayService{cfg: &config.Config{Gateway: config.GatewayConfig{StreamDataIntervalTimeout: 1}}}
	resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{},
		Body: io.NopCloser(io.MultiReader(strings.NewReader(claudeDiagnosticInitialUsage), reader))}
	done := make(chan error, 1)
	go func() {
		_, err := svc.handleResponsesStreamingResponse(resp, c, "claude-opus-5-5", "claude-opus-5-5", nil,
			time.Now(), apicompat.ResponsesClientToolMapping{})
		done <- err
	}()
	select {
	case err := <-done:
		assert.Error(t, err, "an idle stream must finish with an error")
	case <-time.After(2500 * time.Millisecond):
		// Unblock the mock body so this diagnostic never leaves a reader running.
		_ = reader.CloseWithError(io.ErrUnexpectedEOF)
		select {
		case err := <-done:
			t.Logf("forced_close_err=%v", err)
		case <-time.After(time.Second):
			t.Fatal("stream did not exit after fixture cleanup")
		}
		t.Error("Responses bridge ignored StreamDataIntervalTimeout=1s")
	}
}
