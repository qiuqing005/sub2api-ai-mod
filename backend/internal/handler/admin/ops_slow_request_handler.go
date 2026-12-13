package admin

import (
	"net/http"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/gin-gonic/gin"
)

func (h *OpsHandler) GetSlowRequestDiagnostic(c *gin.Context) {
	if h.opsService == nil {
		response.Error(c, http.StatusServiceUnavailable, "Ops service not available")
		return
	}
	id := strings.TrimSpace(c.Query("request_id"))
	if id == "" || len(id) > 135 {
		response.BadRequest(c, "A valid request_id is required")
		return
	}
	detail, err := h.opsService.GetSlowRequestDiagnostic(c.Request.Context(), id)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	c.Header("Cache-Control", "no-store")
	c.Header("X-Content-Type-Options", "nosniff")
	response.Success(c, detail)
}
