package middleware

import (
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ip"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

// Only attach detailed stage timings to outliers. This keeps the normal access
// log compact while making a slow successful request diagnosable from one line.
const slowGatewayTTFTLogThresholdMs int64 = 10_000

// Logger 请求日志中间件
func Logger() gin.HandlerFunc {
	return func(c *gin.Context) {
		// 开始时间
		startTime := time.Now()

		// 请求路径
		path := c.Request.URL.Path
		if shouldObserveGatewayLatency(path) {
			service.BeginOpsGatewayLatencyObservation(c)
		}

		// 处理请求
		c.Next()

		// 跳过健康检查等高频探针路径的日志
		if path == "/health" || path == "/setup/status" {
			return
		}

		endTime := time.Now()
		latency := endTime.Sub(startTime)

		method := c.Request.Method
		statusCode := c.Writer.Status()
		clientIP := ip.GetClientIP(c)
		protocol := c.Request.Proto
		accountID, hasAccountID := c.Request.Context().Value(ctxkey.AccountID).(int64)
		platform, _ := c.Request.Context().Value(ctxkey.Platform).(string)
		model, _ := c.Request.Context().Value(ctxkey.Model).(string)
		reason, rejected := GetIngressRejectReason(c)
		if rejected {
			recordIngressReject(c, reason)
			allowed, droppedSummary := globalIngressRejectAccessSampler.allow(endTime)
			if droppedSummary > 0 {
				logger.FromContext(c.Request.Context()).Info("ingress rejection access logs dropped",
					zap.String("component", "http.access"),
					zap.Uint64("dropped_count", droppedSummary),
					zap.Bool(logger.OpsSystemLogSkipField, true),
				)
			}
			if !allowed {
				return
			}
		}

		fields := []zap.Field{
			zap.String("component", "http.access"),
			zap.Int("status_code", statusCode),
			zap.Int64("latency_ms", latency.Milliseconds()),
			zap.String("client_ip", clientIP),
			zap.String("protocol", protocol),
			zap.String("method", method),
			zap.String("path", path),
		}
		if rejected {
			fields = append(fields,
				zap.String("ingress_reject_reason", string(reason)),
				zap.Bool(logger.OpsSystemLogSkipField, true),
			)
		}
		if hasAccountID && accountID > 0 {
			fields = append(fields, zap.Int64("account_id", accountID))
		}
		if platform != "" {
			fields = append(fields, zap.String("platform", platform))
		}
		if model != "" {
			fields = append(fields, zap.String("model", model))
		}
		if slowFields, ok := slowGatewayLatencyFields(c, latency.Milliseconds()); ok {
			fields = append(fields, slowFields...)
		}

		l := logger.FromContext(c.Request.Context()).With(fields...)
		l.Info("http request completed", zap.Time("completed_at", endTime))

		if len(c.Errors) > 0 {
			l.Warn("http request contains gin errors", zap.String("errors", c.Errors.String()))
		}
	}
}

func slowGatewayLatencyFields(c *gin.Context, requestLatencyMs int64) ([]zap.Field, bool) {
	if c == nil {
		return nil, false
	}

	ttft, ok := gatewayLatencyContextInt64(c, service.OpsTimeToFirstTokenMsKey)
	slowTTFT := ok && ttft >= slowGatewayTTFTLogThresholdMs
	slowStage := false
	for _, key := range []string{
		service.OpsAuthLatencyMsKey,
		service.OpsRoutingLatencyMsKey,
		service.OpsPreUpstreamLatencyMsKey,
		service.OpsUpstreamLatencyMsKey,
		service.OpsResponseLatencyMsKey,
		service.OpsUpstreamTotalLatencyMsKey,
		service.OpsHeadersToFirstVisibleMsKey,
		service.OpsRequestToFirstVisibleMsKey,
		service.OpsUserSlotWaitMsKey,
		service.OpsAccountSlotWaitMsKey,
		service.OpsFailoverRetryWaitMsKey,
	} {
		if value, exists := gatewayLatencyContextInt64(c, key); exists && value >= slowGatewayTTFTLogThresholdMs {
			slowStage = true
			break
		}
	}
	slowRequest := false
	if c.Request != nil && c.Request.URL != nil && shouldObserveGatewayLatency(c.Request.URL.Path) {
		slowRequest = requestLatencyMs >= slowGatewayTTFTLogThresholdMs
	}
	if !slowTTFT && !slowStage && !slowRequest {
		return nil, false
	}

	fields := []zap.Field{
		zap.Bool("slow_gateway_request", true),
	}
	if slowTTFT {
		fields = append(fields,
			zap.Bool("slow_ttft", true),
			zap.Int64("time_to_first_token_ms", ttft),
		)
	}
	for _, item := range []struct {
		key   string
		field string
	}{
		{service.OpsAuthLatencyMsKey, "auth_latency_ms"},
		{service.OpsRoutingLatencyMsKey, "routing_latency_ms"},
		{service.OpsPreUpstreamLatencyMsKey, "pre_upstream_ms"},
		{service.OpsUpstreamLatencyMsKey, "upstream_header_latency_ms"},
		{service.OpsUpstreamTotalLatencyMsKey, "upstream_total_latency_ms"},
		{service.OpsUpstreamAttemptCountKey, "upstream_attempts"},
		{service.OpsUpstream429CountKey, "upstream_429_count"},
		{service.OpsUpstream5xxCountKey, "upstream_5xx_count"},
		{service.OpsUpstreamTransportErrorKey, "upstream_transport_error_count"},
		{service.OpsHeadersToFirstVisibleMsKey, "headers_to_first_visible_ms"},
		{service.OpsRequestToFirstVisibleMsKey, "request_to_first_visible_ms"},
		{service.OpsUserSlotWaitMsKey, "user_slot_wait_ms"},
		{service.OpsAccountSlotWaitMsKey, "account_slot_wait_ms"},
		{service.OpsResponseLatencyMsKey, "response_latency_ms"},
		{service.OpsFailoverRetryWaitMsKey, "failover_retry_wait_ms"},
		{service.OpsFailoverSwitchCountKey, "failover_switches"},
	} {
		value, exists := gatewayLatencyContextInt64(c, item.key)
		if !exists {
			continue
		}
		fields = append(fields, zap.Int64(item.field, value))
	}
	return fields, true
}

func shouldObserveGatewayLatency(path string) bool {
	return strings.HasPrefix(path, "/v1/") ||
		strings.HasPrefix(path, "/openai/v1/") ||
		path == "/responses" ||
		strings.HasPrefix(path, "/responses/") ||
		path == "/chat/completions" ||
		strings.HasPrefix(path, "/backend-api/codex/")
}

func gatewayLatencyContextInt64(c *gin.Context, key string) (int64, bool) {
	if c == nil || key == "" {
		return 0, false
	}
	value, ok := c.Get(key)
	if !ok {
		return 0, false
	}
	switch typed := value.(type) {
	case int64:
		return typed, typed >= 0
	case int:
		return int64(typed), typed >= 0
	case int32:
		return int64(typed), typed >= 0
	case float64:
		return int64(typed), typed >= 0
	default:
		return 0, false
	}
}
