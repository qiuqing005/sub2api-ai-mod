package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestClaudeRequestSizeErrorJSONProtocols(t *testing.T) {
	for _, path := range []string{"/v1/messages", "/v1/responses", "/v1/chat/completions"} {
		t.Run(path, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, path, nil)
			err := fmt.Errorf("build upstream: %w", &service.ClaudeRequestSizeError{
				Kind: "text_bytes", RawBytes: 40_000_000, TextBytesAtLeast: 39_999_000, LimitBytes: 32_000_000,
			})
			h := &GatewayHandler{}
			require.True(t, h.handleClaudeRequestSizeError(c, err, false))
			require.Equal(t, http.StatusBadRequest, rec.Code)
			require.Contains(t, rec.Header().Get("Content-Type"), "application/json")
			var envelope map[string]any
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &envelope))
			object := envelope["error"].(map[string]any)
			require.Equal(t, "context_length_exceeded", object["code"])
			require.Equal(t, "invalid_request_error", object["type"])
			require.Contains(t, object["message"], "not sent upstream")
			require.Equal(t, path == "/v1/messages", envelope["type"] == "error")
			require.True(t, service.HasOpsClientBusinessLimited(c))
			phase, limited, _, _ := classifyOpsErrorLog(c, "invalid_request_error", err.Error(), "context_length_exceeded", rec.Code)
			require.Equal(t, "request", phase, "request size is not an authentication failure")
			require.True(t, limited)
			require.True(t, service.IsResponseCommitted(c))
			snapshot := rec.Body.String()
			require.True(t, h.handleClaudeRequestSizeError(c, err, false))
			require.Equal(t, snapshot, rec.Body.String(), "never append a second response")
		})
	}
}

func TestClaudeRequestSizeErrorAfterHeartbeat(t *testing.T) {
	for _, path := range []string{"/v1/messages", "/v1/responses", "/v1/chat/completions"} {
		t.Run(path, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, path, nil)
			c.Header("Content-Type", "text/event-stream")
			_, err := c.Writer.WriteString(": ping\n\n")
			require.NoError(t, err)
			c.Writer.Flush()
			sizeErr := &service.ClaudeRequestSizeError{Kind: "wire_bytes", RawBytes: 45_000_000,
				WireBytesAtLeast: 31_000_001, LimitBytes: 31_000_000}
			require.True(t, (&GatewayHandler{}).handleClaudeRequestSizeError(c, sizeErr, false))
			require.Equal(t, http.StatusOK, rec.Code, "committed HTTP status cannot be changed")
			require.Contains(t, rec.Body.String(), "request_too_large")
			require.NotContains(t, rec.Body.String(), "response.completed")
			marker, exists := c.Get(service.OpsStreamErrorKey)
			require.True(t, exists)
			streamErr, ok := marker.(service.OpsStreamError)
			require.True(t, ok)
			require.Equal(t, http.StatusRequestEntityTooLarge, streamErr.IntendedStatus)
			require.Equal(t, "request_too_large", streamErr.Code)
			require.True(t, streamErr.RequestScoped)
			parsedError := parseOpsErrorResponse(rec.Body.Bytes())
			require.True(t, parsedError.StreamFailure)
			require.Equal(t, http.StatusRequestEntityTooLarge, inferStreamFailureStatus(c, parsedError), "persisted SSE error status must remain 413")
			if path == "/v1/responses" {
				require.Contains(t, rec.Body.String(), "response.failed")
			}
			if path == "/v1/messages" {
				require.Contains(t, rec.Body.String(), "event:error\n")
				require.Contains(t, rec.Body.String(), `"type":"request_too_large"`)
			}
			for _, line := range strings.Split(rec.Body.String(), "\n") {
				if strings.HasPrefix(line, "data:") {
					require.True(t, json.Valid([]byte(strings.TrimSpace(line[5:]))))
				}
			}
		})
	}
}

func TestClaudeRequestSizeErrorUpstreamAttributionAfterHeartbeat(t *testing.T) {
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	c.Set(service.OpsUpstreamStatusCodeKey, 413)
	c.Set(service.OpsUpstreamErrorMessageKey, "upstream request too large")
	c.Header("Content-Type", "text/event-stream")
	_, err := c.Writer.WriteString(": ping\n\n")
	require.NoError(t, err)
	c.Writer.Flush()
	require.True(t, (&GatewayHandler{}).handleClaudeRequestSizeError(c,
		&service.ClaudeRequestSizeError{Kind: "wire_bytes", UpstreamStatus: 413}, true))
	require.False(t, service.HasOpsClientBusinessLimited(c))
	value, _ := c.Get(service.OpsStreamErrorKey)
	marker := value.(service.OpsStreamError)
	require.False(t, marker.RequestScoped, "real upstream attribution must survive heartbeat errors")
	require.Equal(t, 413, marker.UpstreamStatus)
	require.Contains(t, rec.Body.String(), "response.failed")
	require.NotContains(t, rec.Body.String(), "not sent upstream")
}

func TestClaudeLocalSizeErrorDoesNotBlameEarlierUpstreamAttempt(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	c.Set(service.OpsUpstreamStatusCodeKey, 503)
	require.True(t, (&GatewayHandler{}).handleClaudeRequestSizeError(c,
		&service.ClaudeRequestSizeError{Kind: "wire_bytes", LimitBytes: 31_000_000}, false))
	phase, limited, _, _ := classifyOpsErrorLog(c, "invalid_request_error", "request too large", "request_too_large", 413)
	require.Equal(t, "request", phase)
	require.True(t, limited)
	previousStatus := 503
	entry := &service.OpsInsertErrorLogInput{UpstreamStatusCode: &previousStatus}
	suppressOpsUpstreamAttributionForLocalModelConfiguration(c, entry)
	require.Nil(t, entry.UpstreamStatusCode)
}

func TestClaudeRequestSizeErrorDoesNotHandleOtherFailures(t *testing.T) {
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	h := &GatewayHandler{}
	require.False(t, h.handleClaudeRequestSizeError(c, errors.New("other error"), false))
	require.Empty(t, rec.Body.String())
	ctx, cancel := context.WithCancel(c.Request.Context())
	cancel()
	c.Request = c.Request.WithContext(ctx)
	require.True(t, h.handleClaudeRequestSizeError(c, &service.ClaudeRequestSizeError{Kind: "wire_bytes"}, false))
	require.Empty(t, rec.Body.String(), "do not write to a canceled client")
}

func TestClaudeRequestSizeErrorOpsQueueIntegration(t *testing.T) {
	for _, path := range []string{"/v1/messages", "/v1/responses", "/v1/chat/completions"} {
		for _, heartbeat := range []bool{false, true} {
			for _, upstreamStatus := range []int{0, 400, 413} {
				t.Run(fmt.Sprintf("%s/heartbeat=%t/upstream=%d", path, heartbeat, upstreamStatus), func(t *testing.T) {
					setupOpsErrorLogTestQueue(t, 2)
					ops := service.NewOpsService(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
					router := gin.New()
					router.Use(OpsErrorLoggerMiddleware(ops))
					router.POST(path, func(c *gin.Context) {
						if upstreamStatus != 0 {
							service.SetOpsUpstreamError(c, upstreamStatus, "upstream size rejection", "metadata-only")
						}
						if heartbeat {
							c.Header("Content-Type", "text/event-stream")
							_, _ = c.Writer.WriteString(": ping\n\n")
							c.Writer.Flush()
						}
						require.True(t, (&GatewayHandler{}).handleClaudeRequestSizeError(c,
							&service.ClaudeRequestSizeError{Kind: "wire_bytes", UpstreamStatus: upstreamStatus, LimitBytes: 31_000_000}, heartbeat))
					})
					rec := httptest.NewRecorder()
					router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path, nil))
					require.Equal(t, int64(1), OpsErrorLogQueueLength(), "exactly one visible failure")
					job := <-opsErrorLogQueue
					require.Equal(t, http.StatusRequestEntityTooLarge, job.entry.StatusCode)
					if upstreamStatus == 0 {
						require.Equal(t, "request", job.entry.ErrorPhase)
						require.Nil(t, job.entry.UpstreamStatusCode)
						require.True(t, job.entry.IsBusinessLimited)
					} else {
						require.Equal(t, "upstream", job.entry.ErrorPhase)
						require.NotNil(t, job.entry.UpstreamStatusCode)
						require.Equal(t, upstreamStatus, *job.entry.UpstreamStatusCode, "normalized client status cannot overwrite genuine upstream status")
					}
				})
			}
		}
	}
}
