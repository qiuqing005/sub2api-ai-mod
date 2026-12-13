package handler

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

const claudeRequestSizeUpstreamRejectedKey = "claude_request_size_upstream_rejected"

// Size rejection is terminal: no account failover, old-turn replay, or usage.
func (h *GatewayHandler) handleClaudeRequestSizeError(c *gin.Context, err error, streamStarted bool) bool {
	var sizeErr *service.ClaudeRequestSizeError
	if !errors.As(err, &sizeErr) {
		return false
	}
	if c == nil || c.Writer == nil {
		return true
	}
	if sizeErr.UpstreamStatus == 0 || sizeErr.Cached {
		service.MarkOpsClientBusinessLimited(c, service.OpsClientBusinessLimitedReasonRequestSize)
	} else {
		c.Set(claudeRequestSizeUpstreamRejectedKey, true)
	}
	if c.Request != nil && errors.Is(c.Request.Context().Err(), context.Canceled) {
		failoverClientGone(c)
		return true
	}
	if service.IsResponseCommitted(c) {
		return true
	}
	service.MarkResponseCommitted(c)
	notice := service.GetClaudeSizeNoticeResult(c)
	message := claudeSizeNoticeMessage(sizeErr, notice)
	c.Set(claudeSizeNoticeOpsMessageKey, sizeErr.Error())
	status := sizeErr.HTTPStatus()
	isMessages := c.Request != nil && strings.HasSuffix(strings.TrimRight(c.Request.URL.Path, "/"), "/messages")
	errType := "invalid_request_error"
	if isMessages && status == http.StatusRequestEntityTooLarge {
		errType = "request_too_large"
	}
	if streamStarted || c.Writer.Written() || (notice != nil && notice.Text != "" && notice.Stream) {
		service.MarkOpsStreamErrorValue(c, service.OpsStreamError{
			ErrType: errType, Code: sizeErr.ClientCode(), Message: sizeErr.Error(),
			IntendedStatus: status, RequestScoped: sizeErr.UpstreamStatus == 0 || sizeErr.Cached,
		})
		if notice != nil && notice.Text != "" {
			writeClaudeSizeNoticeStream(c, notice, errType, sizeErr.ClientCode(), message)
			return true
		}
		if isMessages {
			c.SSEvent("error", gin.H{"type": "error", "error": gin.H{
				"type": errType, "code": sizeErr.ClientCode(), "message": message,
			}})
			c.Writer.Flush()
			return true
		}
		h.handleStreamingAwareErrorWithCode(c, status, errType, sizeErr.ClientCode(), message, true)
		return true
	}
	object := gin.H{"type": errType, "code": sizeErr.ClientCode(), "message": message}
	envelope := gin.H{"error": object}
	if isMessages {
		envelope["type"] = "error"
	}
	c.Header("Content-Type", "application/json")
	c.JSON(status, envelope)
	return true
}
