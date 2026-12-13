package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"
	"time"

	pkghttputil "github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ip"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"go.uber.org/zap"
)

type recognitionSlotOwnerKey struct{}

func (h *OpenAIGatewayHandler) DeepSeekMedia(tool service.DeepSeekMediaTool) gin.HandlerFunc {
	return func(c *gin.Context) {
		started := false
		defer h.recoverResponsesPanic(c, &started)
		key, ok := middleware.GetAPIKeyFromContext(c)
		if !ok || key == nil || key.User == nil {
			h.errorResponse(c, 401, "authentication_error", "Invalid API key")
			return
		}
		subject, ok := middleware.GetAuthSubjectFromContext(c)
		if !ok || subject.UserID != key.User.ID || key.GroupID == nil || key.Group == nil || key.Group.ID != *key.GroupID ||
			key.Group.Platform != service.PlatformDeepseek || (key.Group.ModelAllowlistEnabled() && !key.Group.ModelAllowlist.Allows(tool.Label())) {
			h.errorResponse(c, 404, "not_found_error", "Tool is not available for this group")
			return
		}
		if _, ok := tool.Quote(key.Group, 1); !ok {
			h.errorResponse(c, 503, "tool_price_not_configured", "No group price configured for this tool")
			return
		}
		log := requestLogger(c, "handler.deepseek.media", zap.String("tool", string(tool)), zap.Int64("api_key_id", key.ID))
		if !h.ensureResponsesDependencies(c, log) {
			return
		}
		if h.gatewayService.DeepSeekMediaRestricted(c.Request.Context(), *key.GroupID, tool) {
			h.errorResponse(c, 404, "not_found_error", "Tool is not available for this channel")
			return
		}
		setOpenAIClientTransportHTTP(c)
		setOpsRequestContext(c, tool.Label(), tool == service.DeepSeekTTS)
		setOpsEndpointContext(c, "", int16(service.RequestTypeSync))
		if tool == service.DeepSeekASR || tool == service.DeepSeekOCR {
			// Acquisition still observes client cancellation; only release ownership changes.
			c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), recognitionSlotOwnerKey{}, true))
		}
		release, acquired := h.acquireResponsesUserSlot(c, subject.UserID, subject.Concurrency, false, &started, log)
		if !acquired {
			return
		}
		if release != nil {
			defer release()
		}
		sub, _ := middleware.GetSubscriptionFromContext(c)
		ctx := c.Request.Context()
		platform := service.QuotaPlatform(ctx, key)
		billingError := func(err error) {
			status, code, message, after := billingErrorDetails(err)
			if after > 0 {
				c.Header("Retry-After", strconv.Itoa(after))
			}
			h.errorResponse(c, status, code, message)
		}
		if err := h.billingCacheService.CheckBillingEligibility(ctx, key.User, key, key.Group, sub, platform); err != nil {
			billingError(err)
			return
		}
		body, err := pkghttputil.ReadRequestBodyWithPrealloc(c.Request)
		if err != nil {
			if !handleRequestBodyReadError(c, log, err) {
				h.errorResponse(c, 400, "invalid_request_error", "Could not read upload")
			}
			return
		}
		units, text, err := validateDeepSeekUpload(tool, c.GetHeader("Content-Type"), body)
		if err != nil {
			h.errorResponse(c, http.StatusBadRequest, "invalid_request_error", err.Error())
			return
		}
		if tool == service.DeepSeekTTS {
			audit, _ := json.Marshal(gin.H{"messages": []gin.H{{"role": "user", "content": text}}})
			if decision := h.checkSecurityAudit(c, log, key, subject, service.ContentModerationProtocolOpenAIChat, tool.Label(), audit); decision != nil && !decision.AllowNextStage {
				h.openAISecurityAuditError(c, decision)
				return
			}
		}
		done, err := reserveInflightBalance(c, h.billingCacheService, h.gatewayService, key, sub, service.InflightEstimateRequest{
			Model: tool.Label(), Kind: service.InflightEstimatePerRequest, DeepSeekTool: tool, Units: units})
		if err != nil {
			billingError(err)
			return
		}
		defer done()
		ctx = c.Request.Context()
		session := h.gatewayService.GenerateSessionHashWithFallback(c, nil, "")
		selection, _, err := h.gatewayService.SelectAccountWithSchedulerForCapability(ctx, key.GroupID, "", session, "", nil,
			service.OpenAIUpstreamTransportHTTPSSE, service.OpenAIEndpointCapabilityDeepSeekMedia, false, false, false, service.PlatformDeepseek)
		if err != nil || selection == nil || selection.Account == nil {
			h.errorResponse(c, 503, "api_error", "No DeepSeek tool account available")
			return
		}
		setOpsSelectedAccount(c, selection.Account.ID, selection.Account.Platform)
		accountDone, slot := h.acquireResponsesAccountSlot(c, key.GroupID, session, selection, false, &started, log)
		if slot != openAISlotAcquireOK {
			if slot == openAISlotAcquireProfitVetoed {
				h.handleOpenAIProfitVetoExhausted(c, false, log, 1)
			}
			return
		}
		if accountDone != nil {
			defer accountDone()
		}
		a := selection.Account
		res, forwardErr := h.gatewayService.ForwardDeepSeekMedia(ctx, c, a, tool, body, units)
		if res.HasDeepSeekMediaReceipt() {
			ua, addr, hash := c.GetHeader("User-Agent"), ip.GetClientIP(c), service.HashUsageRequestPayload(body)
			input := &service.OpenAIRecordUsageInput{Result: res, APIKey: key, User: key.User, Account: a, Subscription: sub,
				InboundEndpoint: tool.Path(), UpstreamEndpoint: tool.Path(), UserAgent: ua, IPAddress: addr, RequestPayloadHash: hash,
				QuotaPlatform: platform, SessionID: service.ExtractClientSessionID(c), APIKeyService: h.apiKeyService, PricingAt: time.Now()}
			h.submitMandatoryUsageRecordTask(ctx, func(jobCtx context.Context) {
				if err := h.gatewayService.RecordUsage(jobCtx, input); err != nil {
					log.Error("deepseek.media.settlement_failed", zap.Error(err))
				}
			})
		}
		if forwardErr != nil && ctx.Err() == nil {
			if !c.Writer.Written() {
				h.errorResponse(c, 502, "upstream_error", "DeepSeek media request did not complete")
			} else if tool == service.DeepSeekOCR && res == nil && c.Writer.Status() == http.StatusOK {
				// Only whitespace was sent; complete the JSON document with an error.
				c.JSON(http.StatusOK, gin.H{"error": gin.H{"type": "upstream_error", "message": "DeepSeek recognition did not complete"}})
			} else if tool == service.DeepSeekTTS && c.Writer.Status() == http.StatusOK {
				middleware.AbortIncompleteHTTPStream(c)
			}
		}
	}
}

func validateDeepSeekUpload(tool service.DeepSeekMediaTool, contentType string, body []byte) (units int, text string, err error) {
	mt, params, err := mime.ParseMediaType(contentType)
	if err != nil {
		return 0, "", errors.New("invalid Content-Type")
	}
	if tool == service.DeepSeekTTS {
		root := gjson.ParseBytes(body)
		if mt != "application/json" || !json.Valid(body) || !root.IsObject() {
			return 0, "", errors.New("expected a JSON object")
		}
		n := 0
		root.ForEach(func(k, v gjson.Result) bool {
			if strings.EqualFold(k.Str, "text") {
				n++
				if k.Str == "text" && v.Type == gjson.String {
					text = v.Str
				}
			}
			return true
		})
		units = service.DeepSeekTTSCharacters(text)
		if n != 1 || units > 10000 || strings.TrimSpace(text) == "" {
			return 0, "", errors.New("expected one nonempty text field of at most 10000 billable characters")
		}
		return units, text, nil
	}
	if mt != "multipart/form-data" || params["boundary"] == "" {
		return 0, "", errors.New("expected multipart/form-data with a boundary")
	}
	limit := int64(8 << 20)
	units = 120
	if tool == service.DeepSeekOCR {
		limit, units = 100<<20, 1000
	} else if tool != service.DeepSeekASR {
		return 0, "", errors.New("unsupported media tool")
	}
	m := multipart.NewReader(bytes.NewReader(body), params["boundary"])
	found := false
	for i := 0; ; i++ {
		part, err := m.NextRawPart()
		if err == io.EOF {
			break
		}
		if err != nil || i >= 32 {
			return 0, "", errors.New("invalid multipart upload")
		}
		if part.FormName() != "file" {
			n, err := io.Copy(io.Discard, io.LimitReader(part, 65537))
			if err != nil || n > 65536 {
				return 0, "", errors.New("invalid multipart field")
			}
			continue
		}
		if found {
			return 0, "", errors.New("duplicate file field")
		}
		n, err := io.Copy(io.Discard, io.LimitReader(part, limit+1))
		if err != nil || n <= 0 || n > limit {
			return 0, "", errors.New("invalid file size")
		}
		found = true
	}
	if !found {
		return 0, "", errors.New("missing file")
	}
	return units, "", nil
}
