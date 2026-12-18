package admin

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

func (h *UsageHandler) OptimizationStats(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	if !service.UsageInspectionEnabled() {
		response.Error(c, http.StatusNotFound, "Request inspection disabled")
		return
	}
	response.Success(c, service.SnapshotCodexOptimizations())
}

func (h *UsageHandler) CacheDiagnosis(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	if !service.UsageInspectionEnabled() {
		response.Error(c, http.StatusNotFound, "Request inspection disabled")
		return
	}
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		response.BadRequest(c, "Invalid usage record id")
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 4*time.Second)
	defer cancel()
	result, err := h.usageService.CacheDiagnosis(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		response.Error(c, http.StatusNotFound, "Usage record not found")
		return
	}
	if err != nil {
		response.Error(c, http.StatusInternalServerError, "Could not read usage comparison")
		return
	}
	response.Success(c, result)
}
