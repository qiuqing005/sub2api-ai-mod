package admin

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"

	"github.com/Wei-Shaw/sub2api/internal/pkg/browserid"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

func (h *AccountHandler) SetBrowserIdentityService(s *service.BrowserIdentityService) {
	h.browserIdentity = s
}

func (h *AccountHandler) AccountIdentityHealth(c *gin.Context) {
	h.accountIdentityOperation(c, false)
}

func (h *AccountHandler) RestoreBrowserIdentity(c *gin.Context) {
	h.accountIdentityOperation(c, true)
}

func (h *AccountHandler) accountIdentityOperation(c *gin.Context, restore bool) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id < 1 {
		response.BadRequest(c, "Invalid account ID")
		return
	}
	if h.browserIdentity == nil {
		response.Error(c, http.StatusServiceUnavailable, "Browser identity unavailable")
		return
	}
	var result *service.AccountIdentityHealth
	if restore {
		var input struct {
			Generation         int64 `json:"generation" binding:"gt=0"`
			ExpectedGeneration int64 `json:"expected_generation" binding:"gt=0"`
		}
		if c.ShouldBindJSON(&input) != nil || input.Generation >= input.ExpectedGeneration {
			response.BadRequest(c, "Invalid identity version")
			return
		}
		result, err = h.browserIdentity.RestoreVersion(c.Request.Context(), id, input.Generation, input.ExpectedGeneration)
	} else {
		result, err = h.browserIdentity.IdentityHealth(c.Request.Context(), id)
	}
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	c.Header("Cache-Control", "no-store")
	response.Success(c, result)
}

func (h *AccountHandler) BrowserIdentityMetrics(c *gin.Context) {
	if h == nil || h.browserIdentity == nil {
		response.Error(c, 503, "Browser identity unavailable")
		return
	}
	c.Data(http.StatusOK, "text/plain; version=0.0.4; charset=utf-8", []byte(h.browserIdentity.Metrics()))
}

func (h *AccountHandler) GetBrowserIdentitySettings(c *gin.Context) {
	if h == nil || h.browserIdentity == nil {
		response.Error(c, 503, "Browser identity unavailable")
		return
	}
	enabled, err := h.browserIdentity.Enabled(c.Request.Context())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, gin.H{"enabled": enabled, "templates": browserid.Templates(), "stats": h.browserIdentity.Stats()})
}

func (h *AccountHandler) UpdateBrowserIdentitySettings(c *gin.Context) {
	var in struct {
		Enabled *bool `json:"enabled" binding:"required"`
	}
	if err := c.ShouldBindJSON(&in); err != nil {
		response.BadRequest(c, "enabled is required")
		return
	}
	if h.browserIdentity == nil {
		response.Error(c, 503, "Browser identity unavailable")
		return
	}
	if err := h.browserIdentity.SetEnabled(c.Request.Context(), *in.Enabled); err != nil {
		response.ErrorFrom(c, err)
		return
	}
	h.GetBrowserIdentitySettings(c)
}

func (h *AccountHandler) PrepareBrowserIdentity(c *gin.Context) {
	var in service.BrowserPreauthInput
	if err := c.ShouldBindJSON(&in); err != nil {
		response.BadRequest(c, "Invalid browser identity options")
		return
	}
	if h.browserIdentity == nil {
		response.Error(c, 503, "Browser identity unavailable")
		return
	}
	id, err := h.browserIdentity.Prepare(c.Request.Context(), adminActorScope(c), in)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, gin.H{"preauth_id": id, "expires_in": 1800})
}

func (h *AccountHandler) ResetBrowserIdentity(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id < 1 {
		response.BadRequest(c, "Invalid account ID")
		return
	}
	if h.browserIdentity == nil {
		response.Error(c, 503, "Browser identity unavailable")
		return
	}
	account, err := h.browserIdentity.Reset(c.Request.Context(), id)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, h.buildAccountResponseWithRuntime(c.Request.Context(), account))
}

// Only explicitly registered, small JSON authorization endpoints use this
// wrapper. It is never installed on gateway, streaming or account refresh APIs.
func (h *AccountHandler) WithBrowserPreauth(platform string, next gin.HandlerFunc) gin.HandlerFunc {
	return func(c *gin.Context) {
		preauthID := c.GetHeader("X-Browser-Preauth")
		if preauthID == "" {
			next(c)
			return
		}
		const limit = 2 << 20
		body, err := io.ReadAll(io.LimitReader(c.Request.Body, limit+1))
		if err != nil || len(body) > limit {
			response.BadRequest(c, "Authorization payload too large")
			return
		}
		c.Request.Body = io.NopCloser(bytes.NewReader(body))
		var in struct {
			ID      string `json:"browser_preauth_id"`
			ProxyID *int64 `json:"proxy_id"`
		}
		if json.Unmarshal(body, &in) != nil {
			next(c)
			return
		}
		if in.ID != "" && in.ID != preauthID {
			response.BadRequest(c, "Conflicting browser authorization IDs")
			return
		}
		in.ID = preauthID
		if in.ID == "" {
			next(c)
			return
		}
		if h == nil || h.browserIdentity == nil {
			response.Error(c, 503, "Browser identity unavailable")
			return
		}
		ctx, release, err := h.browserIdentity.BeginPreauth(c.Request.Context(), in.ID, adminActorScope(c), platform, in.ProxyID)
		if err != nil {
			response.ErrorFrom(c, err)
			return
		}
		defer release()
		c.Request = c.Request.WithContext(ctx)
		original := c.Writer
		capture := &browserAuthResponse{ResponseWriter: original, status: http.StatusOK, limit: limit}
		c.Writer = capture
		defer func() { c.Writer = original }()
		next(c)
		c.Writer = original
		if capture.overflow {
			response.InternalError(c, "Authorization response too large")
			return
		}
		if capture.status >= 200 && capture.status < 300 {
			var envelope struct {
				Data map[string]any `json:"data"`
			}
			if err := json.Unmarshal(capture.body.Bytes(), &envelope); err != nil {
				response.InternalError(c, "Invalid authorization response")
				return
			}
			if err := h.browserIdentity.RecordAuthorization(ctx, in.ID, adminActorScope(c), platform, in.ProxyID, envelope.Data); err != nil {
				response.ErrorFrom(c, err)
				return
			}
		}
		original.WriteHeader(capture.status)
		_, _ = original.Write(capture.body.Bytes())
	}
}

type browserAuthResponse struct {
	gin.ResponseWriter
	body          bytes.Buffer
	status, limit int
	overflow      bool
}

func (w *browserAuthResponse) WriteHeader(status int) { w.status = status }
func (w *browserAuthResponse) WriteHeaderNow()        {}
func (w *browserAuthResponse) Write(p []byte) (int, error) {
	if w.body.Len()+len(p) > w.limit {
		w.overflow = true
		return 0, fmt.Errorf("authorization response too large")
	}
	return w.body.Write(p)
}
func (w *browserAuthResponse) WriteString(s string) (int, error) { return w.Write([]byte(s)) }
func (w *browserAuthResponse) Status() int                       { return w.status }
func (w *browserAuthResponse) Size() int                         { return w.body.Len() }
func (w *browserAuthResponse) Written() bool                     { return w.body.Len() > 0 }
