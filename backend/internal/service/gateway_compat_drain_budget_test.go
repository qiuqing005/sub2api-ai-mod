package service

import (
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

func TestCompatChatWriteFailureBoundsDrainDespiteHeartbeats(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		writer := &disconnectOnMarkerResponseWriter{ResponseRecorder: httptest.NewRecorder(), marker: "second"}
		c, _ := gin.CreateTestContext(writer)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		reader, upstream := io.Pipe()
		producerDone := make(chan struct{})
		defer func() {
			reader.Close()
			<-producerDone
		}()
		go func() {
			defer close(producerDone)
			defer upstream.Close()
			if _, err := io.WriteString(upstream, anthropicStreamTruncatedBeforeMessageDelta()); err != nil {
				return
			}
			for time.Since(start) < 2*postUsageBillingTimeout {
				time.Sleep(time.Second)
				if _, err := io.WriteString(upstream, ": keepalive\n\n"); err != nil {
					return
				}
			}
		}()
		result, err := newCompatStreamIdleTestService(3).handleCCStreamingFromAnthropic(
			&http.Response{Header: http.Header{}, Body: reader}, c, "test", "test", nil, start)
		require.NoError(t, err)
		require.True(t, writer.failed)
		require.True(t, result.ClientDisconnect)
		require.Equal(t, 20, result.Usage.InputTokens)
		require.Zero(t, writer.writesAfterError)
		require.LessOrEqual(t, time.Since(start), postUsageBillingTimeout,
			"a heartbeat after a downstream write failure must not renew the billing window")
	})
}

func TestCompatChatRecordsTerminalWriteFailure(t *testing.T) {
	writer := &disconnectOnMarkerResponseWriter{ResponseRecorder: httptest.NewRecorder(), marker: "[DONE]"}
	c, _ := gin.CreateTestContext(writer)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	body := io.NopCloser(strings.NewReader(anthropicStreamWithMidStreamText()))
	result, err := newCompatStreamIdleTestService(3).handleCCStreamingFromAnthropic(
		&http.Response{Header: http.Header{}, Body: body}, c, "test", "test", nil, time.Now())
	require.NoError(t, err)
	require.True(t, writer.failed)
	require.True(t, result.ClientDisconnect)
	require.Equal(t, 42, result.Usage.OutputTokens)
	require.Zero(t, writer.writesAfterError)
	require.Zero(t, writer.flushesAfterError)
}
