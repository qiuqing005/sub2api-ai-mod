package admin

import (
	"context"
	"net/http"
	"strconv"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

func (h *SettingHandler) SetStickyBindingCache(cache service.GatewayCache) {
	h.bindings, _ = cache.(service.StickyBindingAdmin)
}

func (h *SettingHandler) GetGatewayRuleHits(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	response.Success(c, h.settingService.GatewayRuleHits())
}

func (h *SettingHandler) PreviewGatewayRules(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 512<<10)
	var req struct {
		Config service.GatewayEnhancements `json:"config"`
		Input  service.GatewayRuleInput    `json:"input"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid preview request")
		return
	}
	out, err := service.PreviewGatewayRules(c.Request.Context(), req.Config, req.Input)
	if err != nil {
		response.BadRequest(c, err.Error())
		return
	}
	response.Success(c, out)
}

func (h *SettingHandler) ListStickyBindings(c *gin.Context) {
	var f service.StickyBindingFilter
	if raw, set := c.GetQuery("account_id"); set {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || id < 1 {
			response.BadRequest(c, "Invalid account ID")
			return
		}
		f.AccountID = id
	}
	if raw, set := c.GetQuery("group_id"); set {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || id < 0 {
			response.BadRequest(c, "Invalid group ID")
			return
		}
		f.GroupID = &id
	}
	h.stickyPage(c, f, c.Query("cursor"), false)
}

func (h *SettingHandler) DetachStickyBindings(c *gin.Context) {
	var req struct {
		Cursor    string `json:"cursor"`
		GroupID   *int64 `json:"group_id"`
		AccountID int64  `json:"account_id"`
		Session   string `json:"session"`
		Scope     string `json:"scope"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || req.AccountID <= 0 || req.GroupID != nil && *req.GroupID < 0 ||
		!(req.Scope == "session" && len(req.Session) == 16 && req.GroupID != nil || req.Scope == "account" && req.Session == "") {
		response.BadRequest(c, "Select a session or an account")
		return
	}
	h.stickyPage(c, service.StickyBindingFilter{AccountID: req.AccountID, GroupID: req.GroupID, Session: req.Session}, req.Cursor, true)
}

func (h *SettingHandler) stickyPage(c *gin.Context, f service.StickyBindingFilter, cursor string, detach bool) {
	c.Header("Cache-Control", "no-store")
	if h.bindings == nil {
		response.Error(c, http.StatusServiceUnavailable, "Session cache unavailable")
		return
	}
	var err error
	if cursor != "" {
		f.Cursor, err = strconv.ParseUint(cursor, 10, 64)
		if err != nil {
			response.BadRequest(c, "Invalid cursor")
			return
		}
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 3*time.Second)
	defer cancel()
	var page service.StickyBindingPage
	if detach {
		page, err = h.bindings.DetachStickyBindings(ctx, f)
	} else {
		page, err = h.bindings.ScanStickyBindings(ctx, f)
	}
	if err != nil {
		response.Error(c, http.StatusServiceUnavailable, "Session cache operation failed; refresh the bindings")
		return
	}
	response.Success(c, page)
}
