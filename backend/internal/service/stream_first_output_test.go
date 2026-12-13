//go:build unit

package service

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestNativeAnthropicFrameAndTerminal(t *testing.T) {
	for _, mode := range []string{"cc", "responses", "cc-buffered", "responses-buffered"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := newNativeAnthropicHangTestService(30)
				w := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(w)
				c.Request = httptest.NewRequest("POST", "/", nil)
				start := time.Now()
				BeginOpsGatewayLatencyObservation(c)
				resp, r, out := newHangingUpstreamResponse()
				defer r.Close()
				defer out.Close()
				wire := strings.Replace(miniAnthropicSSEStream(), "event: content_block_delta\n", "event:content_block_delta\n: keepalive\nid: 42\n", 1)
				wire = strings.Replace(wire, `,"delta":`, ",\ndata: \"delta\":", 1)
				before, after, ok := strings.Cut(wire, "event:content_block_delta")
				require.True(t, ok)
				go func() {
					_, _ = io.WriteString(out, before)
					time.Sleep(3 * time.Second)
					_, _ = io.WriteString(out, "event:content_block_delta"+after)
					// Intentionally leave the socket open after message_stop.
				}()
				var result *OpenAIForwardResult
				var err error
				switch mode {
				case "cc":
					result, err = s.handleCCStreamingFromNativeAnthropic(resp, c, "m", "m", "m", nil, start)
				case "responses":
					result, err = s.handleResponsesStreamingFromNativeAnthropic(resp, c, "m", "m", "m", nil, start, apicompat.ResponsesClientToolMapping{})
				case "cc-buffered":
					result, err = s.handleCCBufferedFromNativeAnthropic(resp, c, "m", "m", "m", nil, start)
				case "responses-buffered":
					result, err = s.handleResponsesBufferedFromNativeAnthropic(resp, c, "m", "m", "m", nil, start, apicompat.ResponsesClientToolMapping{})
				}
				require.NoError(t, err)
				require.Equal(t, 3*time.Second, time.Since(start))
				require.Equal(t, 5, result.Usage.OutputTokens)
				require.Contains(t, w.Body.String(), "Hello")
				if result.Stream {
					require.Equal(t, new(3000), result.FirstTokenMs)
					require.Equal(t, new(int64(3000)), SnapshotTrafficConnection(c, start).FirstVisibleMs)
					marker := "data: [DONE]"
					if mode == "responses" {
						marker = "event: response.completed"
					}
					require.Equal(t, 1, strings.Count(w.Body.String(), marker))
				}
			})
		})
	}
}

func TestBridgeFirstOutputIgnoresCreatedAndFailedFlush(t *testing.T) {
	for _, protocol := range []string{"chat", "messages", "responses", "passthrough"} {
		for _, fail := range []bool{false, true} {
			name := protocol
			if fail {
				name += "/flush_error"
			}
			t.Run(name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					var w http.ResponseWriter = httptest.NewRecorder()
					if fail {
						w = &responsesFlushErrorWriter{httptest.NewRecorder()}
					}
					c, _ := gin.CreateTestContext(w)
					c.Request = httptest.NewRequest("POST", "/", nil)
					start := time.Now()
					BeginOpsGatewayLatencyObservation(c)
					time.Sleep(50 * time.Millisecond)
					MarkOpsUpstreamHeadersReceived(c)
					_, wire := oauthSpeedFixture(1, 8)
					intro, text, _ := strings.Cut(wire, "\n\n")
					resp, r, out := newHangingUpstreamResponse()
					defer r.Close()
					go func() {
						defer out.Close()
						_, _ = io.WriteString(out, intro+"\n\n")
						time.Sleep(3 * time.Second)
						_, _ = io.WriteString(out, text)
					}()
					s := newOpenAIImageGenerationControlTestService(nil)
					a := &Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
					var first *int
					switch protocol {
					case "chat", "messages":
						var res *OpenAIForwardResult
						var err error
						if protocol == "chat" {
							res, err = s.handleChatStreamingResponse(resp, c, a, "m", "m", "m", start, 1)
						} else {
							res, err = s.handleAnthropicStreamingResponse(resp, c, a, "m", "m", "m", start)
						}
						require.NoError(t, err)
						first = res.FirstTokenMs
					case "responses":
						res, err := s.handleStreamingResponse(c.Request.Context(), resp, c, a, start, "m", "m")
						require.NoError(t, err)
						first = res.firstTokenMs
					case "passthrough":
						res, err := s.handleStreamingResponsePassthrough(c.Request.Context(), resp, c, a, start, "m", "m")
						require.NoError(t, err)
						first = res.firstTokenMs
					}
					m := SnapshotTrafficConnection(c, start)
					if fail {
						require.Nil(t, m.FirstVisibleMs)
						require.Nil(t, first)
					} else {
						require.Equal(t, new(3050), first)
						require.Equal(t, new(int64(3050)), m.FirstVisibleMs)
					}
				})
			})
		}
	}
}

func TestUsageRetryStreamStatusAndDuration(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest("POST", "/v1/responses", nil)
		start := time.Now()
		send := func() *http.Response {
			resp, err := observeGatewayUpstream(c, func() (*http.Response, error) {
				time.Sleep(50 * time.Millisecond)
				return &http.Response{StatusCode: 200, Header: http.Header{}}, nil
			})
			require.NoError(t, err)
			return resp
		}
		s := newOpenAIImageGenerationControlTestService(nil)
		resp := send()
		time.Sleep(2 * time.Second)
		resp.Body = io.NopCloser(strings.NewReader(`data: {"type":"response.failed","response":{"status":"failed","error":{"code":"rate_limit_exceeded","message":"Concurrency limit exceeded for account, please retry later"}}}` + "\n\n"))
		_, err := s.handleStreamingResponse(c.Request.Context(), resp, c, &Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}, start, "m", "m")
		var failover *UpstreamFailoverError
		require.ErrorAs(t, err, &failover)
		require.Equal(t, 429, failover.StatusCode)
		send()
		before := SnapshotTrafficConnection(c, start)
		require.Equal(t, new(2050), before.RetryDurationMs)
		require.Equal(t, []UsageAttempt{
			{StartedAtMs: start.UnixMilli(), Discarded: true, Status: 200, ElapsedMs: 50, StreamStatus: 429, StreamFailureMs: 2050},
			{StartedAtMs: start.Add(2050 * time.Millisecond).UnixMilli(), Status: 200, ElapsedMs: 50},
		}, before.RetryAttempts)
		time.Sleep(200 * time.Millisecond)
		RecordOpsUpstreamSemanticStatus(c, 503)
		send()
		require.Zero(t, before.RetryAttempts[1].StreamStatus)
		after := SnapshotTrafficConnection(c, start)
		require.Equal(t, 503, after.RetryAttempts[1].StreamStatus)
		require.EqualValues(t, 250, after.RetryAttempts[1].StreamFailureMs)
		require.Equal(t, 2, SnapshotUsageRequestMetrics(c).RetryCount)
		BeginOpsStreamTurn(c, 2)
		send()
		send()
		require.Zero(t, SnapshotTrafficConnection(c, start).RetryAttempts[0].StreamStatus)
	})
}

type delayedGeminiMetricsUpstream struct {
	HTTPUpstream
	calls int
}

func (u *delayedGeminiMetricsUpstream) Do(*http.Request, string, int64, int) (*http.Response, error) {
	u.calls++
	if u.calls == 1 {
		time.Sleep(2 * time.Second)
		return &http.Response{StatusCode: 503, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"error":{"message":"test"}}`))}, nil
	}
	time.Sleep(150 * time.Millisecond)
	resp, _, out := newHangingUpstreamResponse()
	go func() {
		defer out.Close()
		_, _ = io.WriteString(out, "data: {\"usageMetadata\":{\"promptTokenCount\":4}}\n\n")
		time.Sleep(90 * time.Second)
		_, _ = io.WriteString(out, `data: {"candidates":[{"content":{"parts":[{"text":"answer"}]}}]}`+"\n\n")
	}()
	return resp, nil
}

func TestGeminiPseudoStreamPreservesWaitAndSeparatesRetries(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		up := &delayedGeminiMetricsUpstream{}
		s := &GeminiMessagesCompatService{httpUpstream: up, cfg: &config.Config{Gateway: config.GatewayConfig{StreamDataIntervalTimeout: 30, MaxSameAccountRetriesGemini: 1}}}
		body := []byte(`{"model":"gemini-3.8-flash","stream":true,"messages":[{"role":"user","content":"hi"}]}`)
		c, w := newAntigravityCompatContext("POST", "/v1/chat/completions", body)
		res, err := s.ForwardAsChatCompletions(c.Request.Context(), c, geminiCompatThinkingTestAccount(), body)
		require.NoError(t, err)
		require.Contains(t, w.Body.String(), "answer")
		require.Contains(t, w.Body.String(), "[DONE]")
		require.Equal(t, new(90150), res.FirstTokenMs)
		require.Equal(t, 2, up.calls)
		m := SnapshotTrafficConnection(c, start)
		require.Equal(t, new(time.Since(start).Milliseconds()), m.FirstVisibleMs)
		require.EqualValues(t, *m.RetryDurationMs+*res.FirstTokenMs, *m.FirstVisibleMs)
	})
}

func TestOAuthHTTPHistoryBatchesFlagsAndGroupTier(t *testing.T) {
	base, wire := oauthSpeedFixture(128, 64<<10)
	body := bytes.Replace(base, []byte(`"store":false`), []byte(`"store":true`), 1)
	up := &httpUpstreamRecorder{resp: &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(wire))}}
	s := newOpenAIImageGenerationControlTestService(up)
	a := &Account{ID: 2, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Concurrency: 5, Status: StatusActive, Schedulable: true, Credentials: map[string]any{"access_token": "fixture"}}
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	ctx, release := httputil.WithRequestBodyMemoryBudget(context.Background(), httputil.NewBodyMemoryBudget(int64(2*len(body)+(256<<10))))
	defer release()
	ctx = context.WithValue(ctx, ctxkey.Group, &Group{ID: 1, Platform: PlatformOpenAI, Status: StatusActive, Hydrated: true, ForceOpenAIFast: true})
	c.Request = httptest.NewRequest("POST", "/v1/responses", bytes.NewReader(body)).WithContext(ctx)
	c.Request.Header.Set("User-Agent", "codex_cli_rs/0.144.1")
	read, err := httputil.ReadRequestBodyWithPrealloc(c.Request)
	require.NoError(t, err)
	_, err = s.Forward(ctx, c, a, read)
	require.NoError(t, err)
	require.Len(t, up.requests, 1)
	require.Equal(t, "priority", gjson.GetBytes(up.lastBody, "service_tier").String())
	require.Equal(t, "false", gjson.GetBytes(up.lastBody, "store").Raw)
	require.True(t, bytes.Equal(read, body))
	require.Equal(t, gjson.GetBytes(body, "input").Raw, gjson.GetBytes(up.lastBody, "input").Raw)
}
