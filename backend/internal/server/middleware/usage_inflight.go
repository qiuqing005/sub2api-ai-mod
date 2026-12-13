package middleware

import (
	"net/http"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/pkg/requestmodel"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

func proceedWithUsageInflight(c *gin.Context, key *service.APIKey) {
	ws := strings.EqualFold(c.GetHeader("Upgrade"), "websocket")
	path := c.Request.URL.Path
	if key != nil && len(key.RoutePolicy.AccountIDs) > 0 {
		c.Request = c.Request.WithContext(service.WithKeyPolicy(c.Request.Context(), key.RoutePolicy))
	}
	if key != nil && key.RoutePolicy.MaxInputTokens > 0 && c.Request.Method == http.MethodPost && !ws &&
		(strings.Contains(path, "/responses") || strings.HasSuffix(path, "/messages") || strings.HasSuffix(path, "/completions") || strings.Contains(strings.ToLower(path), "generatecontent")) {
		body, err := httputil.ReadRequestBodyWithPrealloc(c.Request)
		if err != nil {
			if !RejectRequestBodyReadError(c, "middleware.key_input_limit", err) {
				AbortWithRequestBodyReadFailure(c, "middleware.key_input_limit", err)
			}
			return
		}
		requestmodel.ResetRequestBody(c.Request, body)
		if err = key.RoutePolicy.CheckInput(body); err != nil {
			AbortWithError(c, 400, "context_length_exceeded", err.Error())
			return
		}
	}
	if key == nil || key.User == nil || (c.Request.Method != http.MethodPost && !ws) ||
		strings.HasSuffix(path, "/count_tokens") || strings.HasSuffix(path, ":countTokens") ||
		strings.HasSuffix(path, "/input_tokens") {
		c.Next()
		return
	}
	// ClientRequestID middleware generates a per-request UUID. Do not use the
	// caller's X-Request-ID for cache identity: simultaneous retries may share it.
	id, _ := c.Request.Context().Value(ctxkey.ClientRequestID).(string)
	snap := service.UsageInflightSnapshot{RequestID: id, UserID: key.User.ID, APIKeyID: key.ID,
		APIKeyName: key.Name, WebSocket: ws, InboundEndpoint: c.FullPath()}
	if key.Group != nil {
		snap.GroupID, snap.GroupName = key.Group.ID, key.Group.Name
	}
	stop := service.ObserveUsageInflight(c, snap)
	defer stop()
	c.Next()
}
