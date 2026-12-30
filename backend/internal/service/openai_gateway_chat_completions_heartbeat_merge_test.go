//go:build unit

package service

import (
	"context"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestChatHeartbeatMergeBusyPrelude(t *testing.T) {
	for _, tc := range []struct {
		name  string
		delta string
	}{
		{"held_role_only", ""},
		{"delivered_text", streamReadFailoverDelta},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c, rec := newStreamReadFailoverContext(context.Background(), "/v1/chat/completions")
				r, w := io.Pipe()
				defer r.Close()
				go func() {
					_, _ = io.WriteString(w, streamReadFailoverCreated)
					for range 8 {
						time.Sleep(300 * time.Millisecond)
						_, _ = io.WriteString(w, "data: {\"type\":\"response.in_progress\"}\n\n")
					}
					if tc.delta != "" {
						_, _ = io.WriteString(w, tc.delta)
					}
					_ = w.CloseWithError(errStreamReadFailoverHTTP2)
				}()

				result, err := runChatStreamReadFailover(c, r, 1, openAISilentRefusalMinRequestBodyBytes)
				const beats = ":\n\n:\n\n"
				body := rec.Body.String()
				require.True(t, strings.HasPrefix(body, beats), "expected heartbeats at 1s and 2s, got %q", body)
				require.Empty(t, rec.Result().Header.Get("X-Request-Id"))
				var failover *UpstreamFailoverError
				if tc.delta == "" {
					require.Equal(t, beats, body)
					require.Equal(t, -1, OpenAICompactKeepaliveAdjustedWrittenSize(c))
					require.ErrorAs(t, err, &failover)
					require.Nil(t, result)
					return
				}
				require.Error(t, err)
				require.NotErrorAs(t, err, &failover)
				require.NotNil(t, result)
				require.Equal(t, new(2400), result.FirstTokenMs)
				require.Contains(t, body, `"content":"partial"`)
				require.Equal(t, len(body)-len(beats), OpenAICompactKeepaliveAdjustedWrittenSize(c))
			})
		})
	}
}

func TestChatHeartbeatMergeFlushFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(&responsesFlushErrorWriter{rec})
		c.Request = httptest.NewRequest("POST", "/v1/chat/completions", nil)
		r, w := io.Pipe()
		defer r.Close()
		go func() {
			time.Sleep(2100 * time.Millisecond)
			_ = w.CloseWithError(io.ErrUnexpectedEOF)
		}()
		result, err := runChatStreamReadFailover(c, r, 1, 0)
		var failover *UpstreamFailoverError
		require.ErrorIs(t, err, io.ErrUnexpectedEOF)
		require.NotErrorAs(t, err, &failover)
		require.NotNil(t, result)
		require.Nil(t, result.FirstTokenMs)
		require.Equal(t, ":\n\n", rec.Body.String())
		require.Positive(t, OpenAICompactKeepaliveAdjustedWrittenSize(c))
	})
}
