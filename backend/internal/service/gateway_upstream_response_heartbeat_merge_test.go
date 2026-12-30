//go:build unit

package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestClaudeHeartbeatMergeReadError(t *testing.T) {
	const ping = "event: ping\ndata: {\"type\":\"ping\"}\n\n"
	const timerPing = "event: ping\ndata: {\"type\": \"ping\"}\n\n"
	const start = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":5}}}\n\n"
	const delta = "data: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"visible\"}}\n\n"
	for _, tc := range []struct {
		name      string
		queue     string
		upstream  string
		wait      time.Duration
		wantRetry bool
	}{
		{"timer_only", "", "", 2100 * time.Millisecond, true},
		{"upstream_ping", "", ping, 0, true},
		{"queue_and_upstream_and_timer", ":\n\n", ping, 1100 * time.Millisecond, true},
		{"message_start_then_timer", "", ping + start, 1100 * time.Millisecond, false},
		{"text_then_ping", "", delta + ping, 0, false},
		{"misleading_event_name", "", "event: ping\n" + delta, 0, false},
		{"ping_with_content", "", "event: ping\ndata: {\"type\":\"ping\",\"delta\":{\"text\":\"visible\"}}\n\n", 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				svc := newStreamingResponseTestGatewayService()
				svc.cfg.Gateway.StreamKeepaliveInterval = 1
				c, rec := newStreamReadFailoverContext(context.Background(), "/v1/messages")
				if tc.queue != "" {
					n, err := c.Writer.WriteString(tc.queue)
					require.NoError(t, err)
					RecordOpenAIStreamKeepaliveBytes(c, n)
					c.Writer.Flush()
				}
				r, w := io.Pipe()
				defer r.Close()
				go func() {
					if tc.upstream != "" {
						_, _ = io.WriteString(w, tc.upstream)
					}
					time.Sleep(tc.wait)
					_ = w.CloseWithError(io.ErrUnexpectedEOF)
				}()
				result, err := svc.handleStreamingResponse(c.Request.Context(), newStreamReadFailoverResponse(r),
					c, &Account{ID: 1}, time.Now(), "model", "model", false)
				var failover *UpstreamFailoverError
				body := rec.Body.String()
				if tc.wantRetry {
					require.ErrorAs(t, err, &failover)
					require.Nil(t, result)
					require.Equal(t, http.StatusBadGateway, failover.StatusCode)
					require.True(t, failover.RetryableOnSameAccount)
					require.Equal(t, -1, OpenAICompactKeepaliveAdjustedWrittenSize(c))
					require.Equal(t, tc.queue+tc.upstream+strings.Repeat(timerPing, int(tc.wait/time.Second)), body)
					return
				}
				require.ErrorIs(t, err, io.ErrUnexpectedEOF)
				require.NotErrorAs(t, err, &failover)
				require.NotNil(t, result)
				require.Equal(t, 1, strings.Count(body, "event: error\n"))
				require.Contains(t, body, `"stream_read_error"`)
				if strings.Contains(tc.upstream, "message_start") {
					require.Equal(t, 5, result.usage.InputTokens)
					require.Contains(t, body, start)
				} else {
					require.Contains(t, body, "visible")
				}
			})
		})
	}
}

func TestClaudeHeartbeatMergeFlushFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		svc := newStreamingResponseTestGatewayService()
		svc.cfg.Gateway.StreamKeepaliveInterval = 1
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(&responsesFlushErrorWriter{rec})
		c.Request = httptest.NewRequest("POST", "/v1/messages", nil)
		r, w := io.Pipe()
		defer r.Close()
		go func() {
			time.Sleep(2100 * time.Millisecond)
			_ = w.CloseWithError(io.ErrUnexpectedEOF)
		}()
		result, err := svc.handleStreamingResponse(c.Request.Context(), newStreamReadFailoverResponse(r),
			c, &Account{ID: 1}, time.Now(), "model", "model", false)
		var failover *UpstreamFailoverError
		require.ErrorIs(t, err, io.ErrUnexpectedEOF)
		require.NotErrorAs(t, err, &failover)
		require.NotNil(t, result)
		require.True(t, result.clientDisconnect)
		require.Nil(t, result.firstTokenMs)
		require.Equal(t, 1, strings.Count(rec.Body.String(), "event: ping\n"))
		require.Positive(t, OpenAICompactKeepaliveAdjustedWrittenSize(c))
	})
}
