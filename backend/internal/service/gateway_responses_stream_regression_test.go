//go:build unit

package service

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const responsesFinalUsageFixture = "data: " + `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":99}}` + "\n\n" +
	"data: " + `{"type":"message_stop"}` + "\n\n"

func TestResponsesStreamReleasesQueueBudget(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil).WithContext(ctx)
	svc := &GatewayService{cfg: &config.Config{Gateway: config.GatewayConfig{
		SSEQueueMaxBytes: 32, StreamDataIntervalTimeout: 1,
	}}}
	wire := claudeDiagnosticInitialUsage + strings.Repeat(": keepalive\n\n", 32) + responsesFinalUsageFixture
	var usage int
	disconnected, err := svc.consumeResponsesAnthropicStream(c, io.NopCloser(strings.NewReader(wire)), func(event *apicompat.AnthropicStreamEvent, _ bool) error {
		if event.Usage != nil {
			usage = event.Usage.OutputTokens
		}
		return nil
	}, nil)
	require.NoError(t, err)
	require.False(t, disconnected)
	require.Equal(t, 99, usage)
}

func TestResponsesStreamTransportLimitDoesNotFinalizePendingTerminal(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	svc := &GatewayService{}
	wire := claudeDiagnosticInitialUsage + "data: " + `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":99}}` + "\n"
	body := io.NopCloser(io.MultiReader(strings.NewReader(wire), sseTransportFailureReader{errSSETransportLimit}))
	stopped := false
	_, err := svc.consumeResponsesAnthropicStream(c, body, func(event *apicompat.AnthropicStreamEvent, _ bool) error {
		stopped = stopped || event.Type == "message_stop"
		return nil
	}, nil)
	require.ErrorIs(t, err, errSSETransportLimit)
	require.False(t, stopped)
}

func TestResponsesStreamFramingAndTerminalValidation(t *testing.T) {
	for _, test := range []struct {
		name, body string
		wantError  bool
	}{
		{"data_only", claudeDiagnosticInitialUsage + responsesFinalUsageFixture, false},
		{"multiline", claudeDiagnosticInitialUsage + "data: {\"type\":\"message_delta\",\ndata: \"delta\":{\"stop_reason\":\"end_turn\"},\ndata: \"usage\":{\"output_tokens\":99}}\n\ndata: {\"type\":\"message_stop\"}\n\n", false},
		{"crlf_comments", strings.ReplaceAll(claudeDiagnosticInitialUsage+": keepalive\n\n"+responsesFinalUsageFixture, "\n", "\r\n"), false},
		{"last_event_without_blank", strings.TrimRight(claudeDiagnosticInitialUsage+responsesFinalUsageFixture, "\n"), false},
		{"clean_eof_after_final_delta", claudeDiagnosticInitialUsage + "data: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":99}}\n\n", false},
		{"missing_usage", claudeDiagnosticInitialUsage + "data: {\"type\":\"message_stop\"}\n\n", true},
		{"missing_reason", claudeDiagnosticInitialUsage + "data: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":99}}\n\ndata: {\"type\":\"message_stop\"}\n\n", true},
		{"missing_start", responsesFinalUsageFixture, true},
		{"duplicate_start", claudeDiagnosticInitialUsage + claudeDiagnosticInitialUsage + responsesFinalUsageFixture, true},
		{"invalid_json", claudeDiagnosticInitialUsage + "data: invalid\n\n", true},
		{"upstream_error", claudeDiagnosticInitialUsage + "data: {\"type\":\"error\"}\n\n", true},
	} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream=%t", test.name, stream), func(t *testing.T) {
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
				svc := &GatewayService{cfg: &config.Config{}}
				resp := &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(test.body))}
				handler := svc.handleResponsesBufferedStreamingResponse
				if stream {
					handler = svc.handleResponsesStreamingResponse
				}
				result, err := handler(resp, c, "claude-opus-5-5", "claude-opus-5-5", nil, time.Now(), apicompat.ResponsesClientToolMapping{})
				if test.name == "upstream_error" && stream {
					require.Error(t, err)
					require.Nil(t, result, "upstream error events are not billed")
					require.NotContains(t, rec.Body.String(), `"status":"completed"`)
					return
				}
				require.NotNil(t, result)
				if test.wantError {
					require.Error(t, err)
					require.NotContains(t, rec.Body.String(), `"status":"completed"`)
					require.Nil(t, result.FirstTokenMs)
					if !stream {
						require.Equal(t, http.StatusBadGateway, rec.Code)
					}
				} else {
					require.NoError(t, err)
					require.Equal(t, 99, result.Usage.OutputTokens)
				}
			})
		}
	}
}

func TestResponsesStreamDisconnectDrainsFinalUsage(t *testing.T) {
	w := &claudeDiagnosticDisconnectedWriter{ResponseRecorder: httptest.NewRecorder()}
	result, _ := runClaudeStreamDiagnostic(t, strings.NewReader(claudeDiagnosticInitialUsage+claudeDiagnosticText+responsesFinalUsageFixture), w)
	require.True(t, result.ClientDisconnect)
	require.Equal(t, 99, result.Usage.OutputTokens)
	require.Nil(t, result.FirstTokenMs)
	require.NotContains(t, w.Body.String(), "event: response.completed")
}

type responsesFlushErrorWriter struct{ *httptest.ResponseRecorder }

func (w *responsesFlushErrorWriter) FlushError() error { return io.ErrClosedPipe }

func TestResponsesStreamFlushFailureIsNotSuccessfulDelivery(t *testing.T) {
	w := &responsesFlushErrorWriter{ResponseRecorder: httptest.NewRecorder()}
	result, err := runClaudeStreamDiagnostic(t, strings.NewReader(claudeDiagnosticInitialUsage+claudeDiagnosticText+responsesFinalUsageFixture), w)
	require.ErrorIs(t, err, context.Canceled)
	require.True(t, result.ClientDisconnect)
	require.Equal(t, 99, result.Usage.OutputTokens)
	require.Nil(t, result.FirstTokenMs)
}

func TestResponsesStreamKeepaliveAndCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reader, writer := io.Pipe()
	defer reader.Close()
	defer writer.Close()
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil).WithContext(ctx)
	svc := &GatewayService{cfg: &config.Config{Gateway: config.GatewayConfig{StreamKeepaliveInterval: 1, StreamDataIntervalTimeout: 4}}}
	beats := 0
	var usage int
	disconnected, err := svc.consumeResponsesAnthropicStream(c, reader, func(event *apicompat.AnthropicStreamEvent, gone bool) error {
		if event.Usage != nil {
			usage = event.Usage.OutputTokens
		}
		return nil
	}, func() error {
		beats++
		cancel()
		go func() { _, _ = io.WriteString(writer, claudeDiagnosticInitialUsage+responsesFinalUsageFixture) }()
		return errResponsesClientDisconnected
	})
	require.NoError(t, err)
	require.True(t, disconnected)
	require.Equal(t, 1, beats)
	require.Equal(t, 99, usage)
}

func TestResponsesStreamCanceledDrainHasDeadline(t *testing.T) {
	if testing.Short() {
		t.Skip("bounded 15-second cancellation test")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	reader, writer := io.Pipe()
	defer reader.Close()
	defer writer.Close()
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil).WithContext(ctx)
	svc := &GatewayService{}
	start := time.Now()
	disconnected, err := svc.consumeResponsesAnthropicStream(c, reader, func(*apicompat.AnthropicStreamEvent, bool) error { return nil }, nil)
	require.True(t, disconnected)
	require.ErrorIs(t, err, context.Canceled)
	require.Less(t, time.Since(start), postUsageBillingTimeout+2*time.Second)
	_, err = reader.Read(make([]byte, 1))
	require.Error(t, err, "timeout must close the upstream and unblock its reader")
}

type responsesWaitingHeadersUpstream struct{}

func (*responsesWaitingHeadersUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	select {
	case <-req.Context().Done():
		return nil, req.Context().Err()
	case <-time.After(3 * time.Second):
		return nil, fmt.Errorf("fixture request was not canceled")
	}
}
func (u *responsesWaitingHeadersUpstream) DoWithTLS(req *http.Request, proxy string, id int64, concurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxy, id, concurrency)
}

func TestForwardAsResponsesCancellationBeforeHeaders(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil).WithContext(ctx)
	svc := &GatewayService{cfg: &config.Config{}, httpUpstream: &responsesWaitingHeadersUpstream{}}
	account := &Account{ID: 510, Platform: PlatformAnthropic, Type: AccountTypeAPIKey, Concurrency: 1, Credentials: map[string]any{"api_key": "fixture"}}
	timer := time.AfterFunc(50*time.Millisecond, cancel)
	defer timer.Stop()
	start := time.Now()
	_, err := svc.ForwardAsResponses(ctx, c, account, []byte(`{"model":"claude-opus-5-5","input":"fixture","stream":true}`), nil)
	require.Error(t, err)
	require.Less(t, time.Since(start), time.Second)
}

func TestResponsesBufferedInputDeltaSupersedesSeed(t *testing.T) {
	payload := claudeDiagnosticInitialUsage + "data: " + `{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_fixture","name":"fixture","input":{"old":true}}}` + "\n\n" +
		"data: " + `{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"new\":true}"}}` + "\n\n" + responsesFinalUsageFixture
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	svc := &GatewayService{}
	_, err := svc.handleResponsesBufferedStreamingResponse(&http.Response{Header: http.Header{}, Body: io.NopCloser(strings.NewReader(payload))}, c, "claude-opus-5-5", "claude-opus-5-5", nil, time.Now(), apicompat.ResponsesClientToolMapping{})
	require.NoError(t, err)
	require.Equal(t, `{"new":true}`, gjson.Get(rec.Body.String(), "output.0.arguments").String())
}

func TestResponsesStreamConcurrentIsolation(t *testing.T) {
	const concurrent = 200
	service := &GatewayService{cfg: &config.Config{}}
	var workers sync.WaitGroup
	failures := make(chan error, concurrent)
	for index := range concurrent {
		workers.Add(1)
		go func() {
			defer workers.Done()
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			want := 100 + index
			body := claudeDiagnosticInitialUsage + claudeDiagnosticText + strings.ReplaceAll(responsesFinalUsageFixture, ":99", fmt.Sprintf(":%d", want))
			result, err := service.handleResponsesStreamingResponse(&http.Response{Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, c,
				"claude-opus-5-5", "claude-opus-5-5", nil, time.Now(), apicompat.ResponsesClientToolMapping{})
			if err != nil || result == nil || result.Usage.OutputTokens != want || result.FirstTokenMs == nil ||
				strings.Count(recorder.Body.String(), "event: response.completed\n") != 1 {
				failures <- fmt.Errorf("stream %d did not preserve its own terminal usage: %v", index, err)
			}
		}()
	}
	workers.Wait()
	close(failures)
	for err := range failures {
		t.Error(err)
	}
}
