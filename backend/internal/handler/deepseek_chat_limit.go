package handler

import (
	"net/http"

	pkghttputil "github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

const deepSeekChatLimit int64 = 48 << 20

func (h *OpenAIGatewayHandler) rejectDeepSeekChatSize(c *gin.Context, key *service.APIKey, size int64, messages bool) bool {
	if size <= deepSeekChatLimit || key == nil || key.Group == nil {
		return false
	}
	target, resolved := service.ResolvedTargetPlatformFromContext(c.Request.Context())
	if !resolved {
		target = key.Group.Platform
	}
	if target != service.PlatformDeepseek {
		return false
	}
	switch NormalizeInboundEndpoint(c.Request.URL.Path) {
	case EndpointResponses, EndpointChatCompletions, EndpointMessages:
	default:
		return false
	}
	send := h.errorResponse
	if messages {
		send = h.anthropicErrorResponse
	}
	send(c, http.StatusRequestEntityTooLarge, "invalid_request_error", pkghttputil.BodyTooLargeMessage(deepSeekChatLimit))
	return true
}
