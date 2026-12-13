package handler

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	pkghttputil "github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

func beginOpsSlowRequestCapture(c *gin.Context, ops *service.OpsService) func() {
	if c.Request == nil || c.Request.Method != http.MethodPost || c.Request.Body == nil ||
		!ops.SlowRequestCaptureEnabled(c.Request.Context()) {
		return func() {}
	}
	path := c.Request.URL.Path
	if !strings.HasSuffix(path, "/responses") && !strings.HasSuffix(path, "/messages") &&
		!strings.HasSuffix(path, "/chat/completions") {
		return func() {}
	}
	if ct := c.ContentType(); ct != "" && ct != "application/json" {
		return func() {}
	}
	started := time.Now()
	var body []byte
	var bodyBytes int64
	observed := false
	encoding := c.GetHeader("Content-Encoding")
	c.Request = pkghttputil.WithRequestBodyObserver(c.Request, func(decoded []byte) {
		if observed {
			return
		}
		observed = true
		bodyBytes = int64(len(decoded))
		if len(decoded) <= service.OpsSlowRequestBodyLimit {
			body = decoded
		}
	})
	if preread, ok := c.Request.Body.(*pkghttputil.PrereadBody); ok {
		observed = true
		bodyBytes = int64(len(preread.Bytes()))
		if bodyBytes <= service.OpsSlowRequestBodyLimit {
			body = preread.Bytes()
		}
	}
	trace := &service.OpsSlowRequestTrace{Started: started}
	c.Set(service.OpsSlowRequestTraceKey, trace)
	return func() {
		duration := time.Since(started)
		if !service.IsSlowRequestDiagnostic(c, duration) {
			return
		}
		apiKey := getOpsAPIKey(c)
		if apiKey == nil || apiKey.ID <= 0 {
			return
		}
		requestID, _ := c.Request.Context().Value(ctxkey.RequestID).(string)
		clientID, _ := c.Request.Context().Value(ctxkey.ClientRequestID).(string)
		if requestID == "" {
			requestID = c.Writer.Header().Get("X-Request-Id")
		}
		if requestID == "" || len(requestID) > 128 || len(clientID) > 128 {
			return
		}
		metadata, err := json.Marshal(map[string]any{
			"path": path, "model": boundedDiagnosticText(c.GetString(opsModelKey), 256), "stream": c.GetBool(opsStreamKey),
			"user_id": apiKey.UserID, "api_key_id": apiKey.ID, "group_id": apiKey.GroupID,
			"account_id": c.GetInt64(opsAccountIDKey), "status": c.Writer.Status(),
			"duration_ms": duration.Milliseconds(), "request_body_read_ms": pkghttputil.RequestBodyReadMillis(c.Request),
			"body_observed": observed, "content_encoding": boundedDiagnosticText(encoding, 32),
			"client":  boundedDiagnosticText(c.GetHeader("User-Agent"), 512),
			"timings": service.OpsSlowRequestTimings(c), "stream_trace": trace,
		})
		if err != nil {
			return
		}
		ops.EnqueueSlowRequestDiagnostic(&service.OpsSlowRequestDiagnostic{
			RequestID: requestID, ClientRequestID: clientID, CreatedAt: started,
			ExpiresAt: started.Add(7 * 24 * time.Hour), BodyBytes: bodyBytes, Metadata: metadata,
		}, body)
	}
}

func boundedDiagnosticText(value string, limit int) string {
	if len(value) > limit {
		return strings.ToValidUTF8(value[:limit], "")
	}
	return value
}
