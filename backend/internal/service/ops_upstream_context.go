package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// Gin context keys used by Ops error logger for capturing upstream error details.
// These keys are set by gateway services and consumed by handler/ops_error_logger.go.
const (
	OpsUpstreamStatusCodeKey   = "ops_upstream_status_code"
	OpsUpstreamErrorMessageKey = "ops_upstream_error_message"
	OpsUpstreamErrorDetailKey  = "ops_upstream_error_detail"
	OpsUpstreamErrorsKey       = "ops_upstream_errors"
	OpsUpstreamModelKey        = "ops_upstream_model"

	// OpsUpstreamEndpointKey 保存最近一次真实出站尝试的端点路径。由各实际
	// forwarder 在发送前写入；GetUpstreamEndpoint（handler）优先消费它，
	// 使失败日志报告真实上游路径而不是按 group/platform 推导的入站路径
	// （例如 composite 组 inbound=/v1/chat/completions 实际打到 /v1/messages）。
	OpsUpstreamEndpointKey = "ops_upstream_endpoint"

	// Optional stage latencies (milliseconds) for troubleshooting and alerting.
	OpsAuthLatencyMsKey           = "ops_auth_latency_ms"
	OpsRoutingLatencyMsKey        = "ops_routing_latency_ms"
	OpsPreUpstreamLatencyMsKey    = "ops_pre_upstream_latency_ms"
	OpsUpstreamLatencyMsKey       = "ops_upstream_latency_ms"
	OpsUpstreamTotalLatencyMsKey  = "ops_upstream_total_latency_ms"
	OpsUpstreamAttemptCountKey    = "ops_upstream_attempt_count"
	OpsUpstreamFirstAttemptAtKey  = "ops_upstream_first_attempt_at"
	OpsUpstreamLastAttemptAtKey   = "ops_upstream_last_attempt_at"
	OpsUpstream429CountKey        = "ops_upstream_429_count"
	OpsUpstream5xxCountKey        = "ops_upstream_5xx_count"
	OpsUpstreamTransportErrorKey  = "ops_upstream_transport_error_count"
	OpsUpstreamHeadersAtKey       = "ops_upstream_headers_at"
	opsFirstVisibleAtKey          = "ops_first_visible_at"
	OpsHeadersToFirstVisibleMsKey = "ops_headers_to_first_visible_ms"
	OpsRequestToFirstVisibleMsKey = "ops_request_to_first_visible_ms"
	OpsUserSlotWaitMsKey          = "ops_user_slot_wait_ms"
	OpsAccountSlotWaitMsKey       = "ops_account_slot_wait_ms"
	OpsResponseLatencyMsKey       = "ops_response_latency_ms"
	OpsTimeToFirstTokenMsKey      = "ops_time_to_first_token_ms"
	OpsFailoverRetryWaitMsKey     = "ops_failover_retry_wait_ms"
	OpsFailoverSwitchCountKey     = "ops_failover_switch_count"
	OpsLatencyObservationStartKey = "ops_latency_observation_started_at"
	OpsLatencyObservationReadyKey = "ops_latency_observation_ready"
	// OpenAI WS 关键观测字段
	OpsOpenAIWSQueueWaitMsKey = "ops_openai_ws_queue_wait_ms"
	OpsOpenAIWSConnPickMsKey  = "ops_openai_ws_conn_pick_ms"
	OpsOpenAIWSConnReusedKey  = "ops_openai_ws_conn_reused"
	OpsOpenAIWSConnIDKey      = "ops_openai_ws_conn_id"

	// OpsSkipPassthroughKey 由 applyErrorPassthroughRule 在命中 skip_monitoring=true 的规则时设置。
	// ops_error_logger 中间件检查此 key，为 true 时跳过错误记录。
	OpsSkipPassthroughKey = "ops_skip_passthrough"

	// OpsStreamErrorKey 保存 handleStreamingAwareError 在「响应已固化为 HTTP 200 的 SSE 流」
	// 上就地(in-band)补发错误帧时记录的 OpsStreamError。因为 wire 状态码停留在 200，
	// ops_error_logger 的 status>=400 采集路径永远不会触发，这类流内失败
	//（例如等待并发槽位超时后回退的限流、Wait 后二次计费校验失败）本会在错误看板里隐形。
	OpsStreamErrorKey  = "ops_stream_error"
	OpsStreamErrorsKey = "ops_stream_errors"
	OpsStreamTurnKey   = "ops_stream_turn"

	// Client-side configuration denials should remain visible in ops_error_logs,
	// but should be excluded from SLA/error-rate calculations.
	// ResponseCommittedKey 由 handleErrorResponse 系列函数在写完 HTTP 错误响应后设置。
	// ensureForwardErrorResponse 检查此 key，为 true 时跳过兜底写入，避免在已完成的 JSON 后追加 SSE。
	ResponseCommittedKey = "response_committed"

	// OpsLocalErrorTypeKey / OpsLocalErrorCodeKey 记录网关以 Google 错误格式回写的错误类型与错误码：
	// Google 错误体没有 type 字段，ops_error_logger 据此按与 Claude / OpenAI 格式错误相同的口径分类。
	OpsLocalErrorTypeKey = "ops_local_error_type"
	OpsLocalErrorCodeKey = "ops_local_error_code"
	// OpsRequestScopedErrorKey 标记失败由请求内容决定（如引用的显式缓存不存在）：只按错误类型分类，
	// 上游错误上下文保留为明细但不参与归因。
	OpsRequestScopedErrorKey = "ops_request_scoped_error"

	OpsClientBusinessLimitedKey                           = "ops_client_business_limited"
	OpsClientBusinessLimitedReasonKey                     = "ops_client_business_limited_reason"
	OpsClientBusinessLimitedReasonIPRestriction           = "api_key_ip_restriction"
	OpsClientBusinessLimitedReasonAPIKeyGroupUnavailable  = "api_key_group_unavailable"
	OpsClientBusinessLimitedReasonAPIKeyGroupUnassigned   = "api_key_group_unassigned"
	OpsClientBusinessLimitedReasonLocalFeatureGate        = "local_feature_gate"
	OpsClientBusinessLimitedReasonLocalPolicyDenied       = "local_policy_denied"
	OpsClientBusinessLimitedReasonRequestSize             = "request_size"
	OpsClientBusinessLimitedReasonLocalModelConfiguration = "local_model_configuration"
)

// UsageRequestMetrics is the request-level retry snapshot persisted with a
// successful usage row. It is derived from the existing gateway observation
// counters so every protocol shares the same accounting.
type UsageRequestMetrics struct {
	RetryCount      int
	RetryDurationMs int
	DrainSettlement bool
	ingress         time.Time
	visibleMs       int
	elapsedMs       int
}

const usageIngressKey = "usage_http_ingress"

func MarkUsageIngress(c *gin.Context, started time.Time) {
	c.Set(usageIngressKey, started)
}

// Keep historical and non-HTTP timing semantics when no client-visible event
// was observed. Never include the time a billing task spent waiting in a queue.
func (m UsageRequestMetrics) logTiming(first *int, elapsed int) (*int, int) {
	if m.ingress.IsZero() || m.elapsedMs < m.visibleMs || m.elapsedMs < 0 {
		return first, elapsed
	}
	return &m.visibleMs, m.elapsedMs
}

type usageRequestMetricsContextKey struct{}
type usageRequestMetricsState struct {
	mu      sync.RWMutex
	metrics UsageRequestMetrics
}

func WithUsageRequestMetrics(ctx context.Context, metrics UsageRequestMetrics) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, usageRequestMetricsContextKey{}, &usageRequestMetricsState{metrics: metrics})
}

func UsageRequestMetricsFromContext(ctx context.Context) UsageRequestMetrics {
	if ctx == nil {
		return UsageRequestMetrics{}
	}
	switch value := ctx.Value(usageRequestMetricsContextKey{}).(type) {
	case *usageRequestMetricsState:
		if value != nil {
			value.mu.RLock()
			defer value.mu.RUnlock()
			return value.metrics
		}
	case UsageRequestMetrics:
		return value
	}
	return UsageRequestMetrics{}
}

// PropagateUsageRequestMetrics preserves the immutable request snapshot while
// the usage worker replaces the request context with its own bounded context.
func PropagateUsageRequestMetrics(parent, base context.Context) context.Context {
	if parent == nil {
		return base
	}
	metrics := UsageRequestMetricsFromContext(parent)
	if !metrics.ingress.IsZero() && metrics.elapsedMs < 0 {
		metrics.elapsedMs = int(time.Since(metrics.ingress).Milliseconds())
	}
	// Capture the outcome before the handler releases its drain tracker.
	// Workers carry only the flag, never the request or the observer.
	if d := NonStreamDisconnectDrainFromContext(parent); d != nil {
		_, disconnected := d.DisconnectedAt()
		metrics.DrainSettlement = metrics.DrainSettlement || disconnected
	}
	return WithUsageRequestMetrics(base, metrics)
}

// SnapshotUsageRequestMetrics converts attempt counters into user-facing
// metrics. Retry duration excludes the final attempt itself and includes the
// accumulated failover/retry wait.
func SnapshotUsageRequestMetrics(c *gin.Context) UsageRequestMetrics {
	if c == nil {
		return UsageRequestMetrics{}
	}
	metrics := usageMetricsFromAttempts(c)
	if at, ok := c.Get(opsFirstVisibleAtKey); ok && opsContextInt64(c, OpsStreamTurnKey) == 0 {
		start, _ := c.Get(usageIngressKey)
		ingress, _ := start.(time.Time)
		visible, _ := at.(time.Time)
		if !ingress.IsZero() && !visible.Before(ingress) {
			metrics.ingress = ingress
			metrics.visibleMs = int(visible.Sub(ingress).Milliseconds())
			metrics.elapsedMs = -1
		}
	}
	if c.Request != nil {
		if state, ok := c.Request.Context().Value(usageRequestMetricsContextKey{}).(*usageRequestMetricsState); ok && state != nil {
			state.mu.Lock()
			state.metrics = metrics
			state.mu.Unlock()
		}
	}
	return metrics
}

func usageMetricsFromAttempts(c *gin.Context) UsageRequestMetrics {
	attempts := opsContextInt64(c, OpsUpstreamAttemptCountKey)
	if attempts <= 1 {
		// Waiting alone isn't another upstream dispatch.
		return UsageRequestMetrics{}
	}
	lastAttempt := opsContextInt64(c, OpsUpstreamLatencyMsKey)
	totalAttempts := opsContextInt64(c, OpsUpstreamTotalLatencyMsKey)
	wait := opsContextInt64(c, OpsFailoverRetryWaitMsKey)
	extra := totalAttempts - lastAttempt
	if extra < 0 {
		extra = 0
	}
	duration := extra + wait
	// Starts include failed-body reads, preparation and waits between attempts.
	// Do not add those waits again when the complete timing is available.
	if first, ok := c.Get(OpsUpstreamFirstAttemptAtKey); ok {
		if last, exists := c.Get(OpsUpstreamLastAttemptAtKey); exists {
			firstAt, firstOK := first.(time.Time)
			lastAt, lastOK := last.(time.Time)
			if firstOK && lastOK {
				duration = lastAt.Sub(firstAt).Milliseconds()
			}
		}
	}
	if duration < 0 {
		duration = 0
	}
	return UsageRequestMetrics{RetryCount: int(attempts - 1), RetryDurationMs: int(duration)}
}

func opsContextInt64(c *gin.Context, key string) int64 {
	if c == nil {
		return 0
	}
	raw, ok := c.Get(key)
	if !ok || raw == nil {
		return 0
	}
	switch value := raw.(type) {
	case int64:
		if value > 0 {
			return value
		}
	case int:
		if value > 0 {
			return int64(value)
		}
	}
	return 0
}

func MarkResponseCommitted(c *gin.Context) { c.Set(ResponseCommittedKey, true) }

func IsResponseCommitted(c *gin.Context) bool {
	v, ok := c.Get(ResponseCommittedKey)
	if !ok {
		return false
	}
	b, _ := v.(bool)
	return b
}

func SetOpsLatencyMs(c *gin.Context, key string, value int64) {
	if c == nil || strings.TrimSpace(key) == "" || value < 0 {
		return
	}
	c.Set(key, value)
}

func addOpsLatencyMs(c *gin.Context, key string, value int64) {
	if c == nil || strings.TrimSpace(key) == "" || value <= 0 {
		return
	}
	current := int64(0)
	if raw, ok := c.Get(key); ok && raw != nil {
		switch typed := raw.(type) {
		case int64:
			if typed > 0 {
				current = typed
			}
		case int:
			if typed > 0 {
				current = int64(typed)
			}
		}
	}
	maxInt64 := int64(^uint64(0) >> 1)
	if current > maxInt64-value {
		current = maxInt64
	} else {
		current += value
	}
	c.Set(key, current)
}

// RecordOpsUpstreamAttempt keeps the existing last-attempt latency field for
// compatibility, while also retaining request-level totals for requests that
// are retried internally or fail over between accounts.
func RecordOpsUpstreamAttempt(c *gin.Context, elapsedMs int64, statusCode int, transportError bool) {
	if c == nil {
		return
	}
	if elapsedMs < 0 {
		elapsedMs = 0
	}
	recordUsageAttempt(c, statusCode, elapsedMs)
	SetOpsLatencyMs(c, OpsUpstreamLatencyMsKey, elapsedMs)
	c.Set(opsLastAttemptStatusKey, int64(statusCode))
	addOpsLatencyMs(c, OpsUpstreamTotalLatencyMsKey, elapsedMs)
	addOpsLatencyMs(c, OpsUpstreamAttemptCountKey, 1)
	countOpsUpstreamStatus(c, statusCode)
	if transportError && statusCode == 0 {
		addOpsLatencyMs(c, OpsUpstreamTransportErrorKey, 1)
	}
	SnapshotUsageRequestMetrics(c)
}

// RecordOpsUpstreamSemanticStatus records a status inferred from a successful
// HTTP stream, such as a Responses response.failed event. Those failures travel
// inside HTTP 200 and therefore cannot be counted from the response headers.
func RecordOpsUpstreamSemanticStatus(c *gin.Context, statusCode int) {
	if c == nil {
		return
	}
	countOpsUpstreamStatus(c, statusCode)
	recordUsageStreamFailure(c, statusCode)
}

func countOpsUpstreamStatus(c *gin.Context, statusCode int) {
	if statusCode == 429 {
		addOpsLatencyMs(c, OpsUpstream429CountKey, 1)
	}
	if statusCode >= 500 && statusCode <= 599 {
		addOpsLatencyMs(c, OpsUpstream5xxCountKey, 1)
	}
}

func RecordOpsFailoverRetryWait(c *gin.Context, elapsedMs int64) {
	addOpsLatencyMs(c, OpsFailoverRetryWaitMsKey, elapsedMs)
	SnapshotUsageRequestMetrics(c)
}

func RecordOpsFailoverSwitch(c *gin.Context) {
	addOpsLatencyMs(c, OpsFailoverSwitchCountKey, 1)
}

// RecordOpsSlotWait records only time spent waiting for a concurrency slot.
// Repeated account waits across failover attempts are accumulated.
func RecordOpsSlotWait(c *gin.Context, slotType string, elapsedMs int64) {
	if c == nil || elapsedMs < 0 {
		return
	}
	key := ""
	switch strings.TrimSpace(slotType) {
	case "user":
		key = OpsUserSlotWaitMsKey
	case "account":
		key = OpsAccountSlotWaitMsKey
	default:
		return
	}
	if elapsedMs == 0 {
		if !opsContextValuePresent(c, key) {
			SetOpsLatencyMs(c, key, 0)
		}
		return
	}
	addOpsLatencyMs(c, key, elapsedMs)
}

func opsContextValuePresent(c *gin.Context, key string) bool {
	if c == nil || strings.TrimSpace(key) == "" {
		return false
	}
	value, exists := c.Get(key)
	return exists && value != nil
}

// MarkOpsUpstreamHeadersReceived records the instant at which the upstream
// HTTP response became available to the gateway. It is intentionally kept in
// the request context so the stream parser can measure hidden/pre-visible
// upstream work without changing the public response or billing path.
func MarkOpsUpstreamHeadersReceived(c *gin.Context) {
	if c == nil {
		return
	}
	c.Set(OpsUpstreamHeadersAtKey, time.Now())
}

// SetOpsFirstVisibleLatency records the elapsed time from the latest upstream
// response headers to the first visible semantic output, once per request.
func SetOpsFirstVisibleLatency(c *gin.Context) {
	if c == nil {
		return
	}
	if opsContextValuePresent(c, OpsHeadersToFirstVisibleMsKey) {
		return
	}
	value, ok := c.Get(OpsUpstreamHeadersAtKey)
	startedAt, ok := value.(time.Time)
	if !ok || startedAt.IsZero() {
		return
	}
	elapsed := time.Since(startedAt).Milliseconds()
	if elapsed < 0 {
		return
	}
	SetOpsLatencyMs(c, OpsHeadersToFirstVisibleMsKey, elapsed)
}

// RecordOpsFirstVisibleOutput preserves the parser's attempt-local TTFT and a
// request-level TTFT that includes slot waits, failover and retry delays.
func RecordOpsFirstVisibleOutput(c *gin.Context, attemptElapsedMs int64) {
	if c == nil {
		return
	}
	recordInflightVisible(c)
	if attemptElapsedMs >= 0 && !opsContextValuePresent(c, OpsTimeToFirstTokenMsKey) {
		SetOpsLatencyMs(c, OpsTimeToFirstTokenMsKey, attemptElapsedMs)
	}
	if !opsContextValuePresent(c, OpsRequestToFirstVisibleMsKey) {
		value, ok := c.Get(OpsLatencyObservationStartKey)
		startedAt, ok := value.(time.Time)
		if ok && !startedAt.IsZero() {
			visibleAt := time.Now()
			elapsed := visibleAt.Sub(startedAt).Milliseconds()
			if elapsed >= 0 {
				c.Set(opsFirstVisibleAtKey, visibleAt)
				SetOpsLatencyMs(c, OpsRequestToFirstVisibleMsKey, elapsed)
				SnapshotUsageRequestMetrics(c)
			}
		}
	}
	SetOpsFirstVisibleLatency(c)
}

// ResetOpsGatewayLatencyObservation clears attempt-local timing state before a
// new HTTP request or WebSocket turn reuses a Gin context.
func ResetOpsGatewayLatencyObservation(c *gin.Context) {
	if c == nil {
		return
	}
	for _, key := range []string{
		OpsPreUpstreamLatencyMsKey,
		opsLastAttemptStatusKey,
		opsRetryAttemptsKey,
		opsFirstStreamFailureKey,
		OpsUpstreamLatencyMsKey,
		OpsUpstreamTotalLatencyMsKey,
		OpsUpstreamAttemptCountKey,
		OpsUpstreamFirstAttemptAtKey,
		OpsUpstreamLastAttemptAtKey,
		OpsUpstream429CountKey,
		OpsUpstream5xxCountKey,
		OpsUpstreamTransportErrorKey,
		OpsUpstreamHeadersAtKey,
		opsFirstVisibleAtKey,
		OpsHeadersToFirstVisibleMsKey,
		OpsRequestToFirstVisibleMsKey,
		OpsUserSlotWaitMsKey,
		OpsAccountSlotWaitMsKey,
		OpsResponseLatencyMsKey,
		OpsTimeToFirstTokenMsKey,
		OpsFailoverRetryWaitMsKey,
		OpsFailoverSwitchCountKey,
		OpsLatencyObservationStartKey,
	} {
		c.Set(key, nil)
	}
	c.Set(OpsLatencyObservationReadyKey, false)
}

// BeginOpsGatewayLatencyObservation initializes request-level timing once.
// Failover calls reuse the same Gin context, so resetting on every Forward
// would discard the attempts that explain a long-tail request.
func BeginOpsGatewayLatencyObservation(c *gin.Context) {
	if c == nil {
		return
	}
	if value, ok := c.Get(OpsLatencyObservationReadyKey); ok {
		if ready, _ := value.(bool); ready {
			return
		}
	}
	ResetOpsGatewayLatencyObservation(c)
	c.Set(OpsLatencyObservationStartKey, time.Now())
	c.Set(OpsLatencyObservationReadyKey, true)
	if c.Request != nil {
		c.Request = c.Request.WithContext(WithUsageRequestMetrics(c.Request.Context(), UsageRequestMetrics{}))
	}
}

// ResetOpsUpstreamAttemptObservation clears the header timestamp that belongs
// only to the next upstream response. Request-level counters and the first
// visible-output timestamp remain intact across failover attempts.
func ResetOpsUpstreamAttemptObservation(c *gin.Context) {
	if c == nil {
		return
	}
	c.Set(OpsUpstreamHeadersAtKey, nil)
}

// SetOpsUpstreamModel stores only the effective model slug for final Ops
// attribution. Call it immediately before an upstream attempt is dispatched.
func SetOpsUpstreamModel(c *gin.Context, model string) {
	if c == nil {
		return
	}
	if model = strings.TrimSpace(model); model != "" {
		c.Set(OpsUpstreamModelKey, model)
	}
}

// ClearOpsUpstreamModel invalidates attempt-scoped model attribution before a
// newly selected account starts credential resolution or upstream dispatch.
func ClearOpsUpstreamModel(c *gin.Context) {
	if c == nil {
		return
	}
	c.Set(OpsUpstreamModelKey, "")
}

// SetOpsUpstreamEndpoint records the endpoint path of the current outbound
// attempt. Call it immediately before the request is dispatched so that error
// paths (404/500, transport failures) still report the real upstream target.
// Only the URL path is stored — never query strings, userinfo or credentials.
func SetOpsUpstreamEndpoint(c *gin.Context, endpoint string) {
	if c == nil {
		return
	}
	if endpoint = strings.TrimSpace(endpoint); endpoint != "" {
		c.Set(OpsUpstreamEndpointKey, endpoint)
	}
}

// GetOpsUpstreamEndpoint returns the endpoint recorded by the latest outbound
// attempt in this request, or "" when no attempt was recorded.
func GetOpsUpstreamEndpoint(c *gin.Context) string {
	if c == nil {
		return ""
	}
	value, exists := c.Get(OpsUpstreamEndpointKey)
	if !exists {
		return ""
	}
	endpoint, _ := value.(string)
	return strings.TrimSpace(endpoint)
}

// ClearOpsUpstreamEndpoint invalidates attempt-scoped endpoint attribution
// before a newly selected account starts its forward attempt.
func ClearOpsUpstreamEndpoint(c *gin.Context) {
	if c == nil {
		return
	}
	c.Set(OpsUpstreamEndpointKey, "")
}

// SetOpsUpstreamRequestTarget snapshots the actual outbound request target and
// the final mapped model immediately before dispatch. It is called by real
// forwarders once the http.Request is built; a request that later fails still
// keeps the metadata for ops error attribution.
func SetOpsUpstreamRequestTarget(c *gin.Context, req *http.Request, model string) {
	if c == nil || req == nil || req.URL == nil {
		return
	}
	SetOpsUpstreamEndpoint(c, req.URL.Path)
	SetOpsUpstreamModel(c, model)
}

func MarkOpsClientBusinessLimited(c *gin.Context, reason string) {
	if c == nil {
		return
	}
	c.Set(OpsClientBusinessLimitedKey, true)
	if reason = strings.TrimSpace(reason); reason != "" {
		c.Set(OpsClientBusinessLimitedReasonKey, reason)
	}
}

func HasOpsClientBusinessLimited(c *gin.Context) bool {
	if c == nil {
		return false
	}
	v, ok := c.Get(OpsClientBusinessLimitedKey)
	if !ok {
		return false
	}
	marked, _ := v.(bool)
	return marked
}

func OpsClientBusinessLimitedReason(c *gin.Context) string {
	if c == nil {
		return ""
	}
	v, ok := c.Get(OpsClientBusinessLimitedReasonKey)
	if !ok {
		return ""
	}
	reason, _ := v.(string)
	return strings.TrimSpace(reason)
}

// SetOpsLocalErrorType 登记响应错误体缺少的错误类型与错误码，并清除请求级失败标记；errType 为空表示不登记。
func SetOpsLocalErrorType(c *gin.Context, errType, code string) {
	if c == nil {
		return
	}
	c.Set(OpsLocalErrorTypeKey, strings.TrimSpace(errType))
	c.Set(OpsLocalErrorCodeKey, strings.TrimSpace(code))
	c.Set(OpsRequestScopedErrorKey, false)
}

// OpsLocalErrorType 返回 SetOpsLocalErrorType 登记的错误类型与错误码；未登记时返回空串。
func OpsLocalErrorType(c *gin.Context) (errType, code string) {
	if c == nil {
		return "", ""
	}
	errType = c.GetString(OpsLocalErrorTypeKey)
	if errType == "" {
		return "", ""
	}
	return errType, c.GetString(OpsLocalErrorCodeKey)
}

// MarkOpsRequestScopedError 登记错误类型，并标记失败由请求内容决定：上游错误上下文不参与 ops 归因。
func MarkOpsRequestScopedError(c *gin.Context, errType string) {
	if c == nil {
		return
	}
	SetOpsLocalErrorType(c, errType, "")
	c.Set(OpsRequestScopedErrorKey, true)
}

// IsOpsRequestScopedError 判断 MarkOpsRequestScopedError 是否标记了本次请求的失败。
func IsOpsRequestScopedError(c *gin.Context) bool {
	return c != nil && c.GetBool(OpsRequestScopedErrorKey)
}

// OpsStreamError 描述承载在 2xx 响应上的带内错误：网关在响应状态已固化为 200 之后
// 就地以 SSE error 帧返回的错误（并发限流回退、Wait 后二次计费校验失败、流开始后才无
// 可用账号等），以及上游 2xx 正文或事件里携带的错误结果（NonStream 标记非流式正文）。
// 由于 HTTP 状态码停留在 2xx，ops_error_logger 中间件在 status<400 分支消费该标记并
// 补记错误日志；标记方是 handler.handleStreamingAwareError 或各 service 的带内检测。
type OpsStreamError struct {
	// ErrType 是写入 SSE 帧的对客错误类型（如 rate_limit_error / upstream_error / api_error）。
	ErrType string
	// Code 是可选的稳定错误分类；用于既保留通用 OpenAI error.type，又向客户端和 Ops
	// 暴露可编程判断的细分类（如 upstream_http2_stream_error）。
	Code string
	// Message 是写入 SSE 帧的对客错误消息。
	Message string
	// IntendedStatus 是流若未固化本应返回的 HTTP 状态码（如并发限流的 429）。
	// 默认仅用于错误分级；CountTowardsSLA 或 RequestScoped 为 true 时也作为 Ops 的逻辑状态码。
	IntendedStatus int
	// CountTowardsSLA 表示虽然 wire 状态已固化为 200，请求在应用语义上仍然失败，
	// Ops 应使用 IntendedStatus 计入错误率/SLA。
	CountTowardsSLA bool
	// Turn identifies a WebSocket turn. HTTP/SSE requests leave it at zero.
	Turn int
	// SkipMonitoring snapshots the rule decision for this visible failure.
	SkipMonitoring  bool
	AccountID       int64
	UpstreamModel   string
	UpstreamStatus  int
	UpstreamMessage string
	UpstreamDetail  string
	UpstreamErrors  []*OpsUpstreamErrorEvent
	// RequestScoped 表示该带内失败是请求级结果（如上游内容策略截停），与本请求此前的
	// 上游尝试无关：分类不受上游错误上下文影响、不快照也不落库上游归因、不继承透传规则的
	// skip_monitoring，按业务限制计，落库状态取 IntendedStatus 以便进入错误列表。
	RequestScoped bool
	// NonStream 表示带内信号来自非流式 2xx 响应体，落库 stream=false。
	NonStream bool
}

const maxOpsStreamErrorsPerRequest = 64

// BeginOpsStreamTurn scopes first-wins deduplication to one WebSocket turn.
func BeginOpsStreamTurn(c *gin.Context, turn int) {
	if c == nil || turn <= 0 {
		return
	}
	ResetOpsGatewayLatencyObservation(c)
	c.Set(usageTimelineKey, nil)
	c.Set(usageIdentityKey, nil)
	c.Set(usageAttemptAccountsKey, nil)
	c.Set(OpsLatencyObservationStartKey, time.Now())
	c.Set(OpsLatencyObservationReadyKey, true)
	c.Set(OpsStreamTurnKey, turn)
	// Rule and attempt state is turn-scoped on a long-lived WS connection.
	c.Set(OpsSkipPassthroughKey, false)
	c.Set(OpsUpstreamErrorsKey, []*OpsUpstreamErrorEvent{})
	c.Set(OpsUpstreamStatusCodeKey, 0)
	c.Set(OpsUpstreamErrorMessageKey, "")
	c.Set(OpsUpstreamErrorDetailKey, "")
}

// MarkOpsStreamError 记录一次就地 SSE 错误，供 ops 日志采集。
// 采用「首个标记生效」策略：同一请求若先后补发多帧（如上游透传错误后又追加通用兜底帧），
// 保留最先记录的根因错误，而不是被后续的 "Upstream request failed" 覆盖。
func MarkOpsStreamError(c *gin.Context, errType, message string, intendedStatus int) {
	markOpsStreamError(c, OpsStreamError{
		ErrType:        errType,
		Message:        message,
		IntendedStatus: intendedStatus,
	})
}

// MarkOpsStreamFailure records an in-band stream error that represents a failed
// request and therefore must count towards Ops error rate/SLA despite HTTP 200
// already being committed on the wire.
func MarkOpsStreamFailure(c *gin.Context, errType, code, message string, intendedStatus int) {
	markOpsStreamError(c, OpsStreamError{
		ErrType:         errType,
		Code:            code,
		Message:         message,
		IntendedStatus:  intendedStatus,
		CountTowardsSLA: true,
	})
}

// MarkOpsStreamErrorValue 以完整的 OpsStreamError 记录一次带内错误，供需要
// RequestScoped / NonStream 等附加语义的调用方使用；首个标记生效的规则不变。
// 调用方只填 ErrType / Code / Message / IntendedStatus / CountTowardsSLA / RequestScoped / NonStream。
// AccountID、UpstreamModel 与 Turn 由请求上下文接管；UpstreamStatus、UpstreamMessage、
// UpstreamDetail、UpstreamErrors 与 SkipMonitoring 在非 RequestScoped 时由上下文接管，
// RequestScoped 时被忽略。
func MarkOpsStreamErrorValue(c *gin.Context, streamErr OpsStreamError) {
	markOpsStreamError(c, streamErr)
}

func markOpsStreamError(c *gin.Context, streamErr OpsStreamError) {
	if c == nil {
		return
	}
	streamErr.ErrType = strings.TrimSpace(streamErr.ErrType)
	streamErr.Code = strings.TrimSpace(streamErr.Code)
	streamErr.Message = strings.TrimSpace(streamErr.Message)
	if !streamErr.RequestScoped {
		streamErr.SkipMonitoring = currentOpsFailureSkipMonitoring(c)
	}
	snapshotOpsStreamErrorContext(c, &streamErr)
	if GetOpenAIClientTransport(c) == OpenAIClientTransportWS {
		if value, ok := c.Get(OpsStreamTurnKey); ok {
			streamErr.Turn, _ = value.(int)
		}
		var errorsForRequest []OpsStreamError
		if value, ok := c.Get(OpsStreamErrorsKey); ok {
			errorsForRequest, _ = value.([]OpsStreamError)
		}
		if len(errorsForRequest) > 0 && errorsForRequest[len(errorsForRequest)-1].Turn == streamErr.Turn {
			return
		}
		errorsForRequest = append(errorsForRequest, streamErr)
		if len(errorsForRequest) > maxOpsStreamErrorsPerRequest {
			errorsForRequest = append([]OpsStreamError(nil), errorsForRequest[len(errorsForRequest)-maxOpsStreamErrorsPerRequest:]...)
		}
		c.Set(OpsStreamErrorsKey, errorsForRequest)
		c.Set(OpsStreamErrorKey, streamErr)
		return
	}
	if _, exists := c.Get(OpsStreamErrorKey); exists {
		return
	}
	c.Set(OpsStreamErrorKey, streamErr)
}

func snapshotOpsStreamErrorContext(c *gin.Context, streamErr *OpsStreamError) {
	if c == nil || streamErr == nil {
		return
	}
	if c.Request != nil {
		if accountID, ok := c.Request.Context().Value(ctxkey.AccountID).(int64); ok && accountID > 0 {
			streamErr.AccountID = accountID
		}
	}
	if value, ok := c.Get(OpsUpstreamModelKey); ok {
		streamErr.UpstreamModel, _ = value.(string)
		streamErr.UpstreamModel = strings.TrimSpace(streamErr.UpstreamModel)
	}
	if streamErr.RequestScoped {
		return
	}
	if value, ok := c.Get(OpsUpstreamStatusCodeKey); ok {
		switch status := value.(type) {
		case int:
			streamErr.UpstreamStatus = status
		case int64:
			streamErr.UpstreamStatus = int(status)
		}
	}
	if value, ok := c.Get(OpsUpstreamErrorMessageKey); ok {
		streamErr.UpstreamMessage, _ = value.(string)
		streamErr.UpstreamMessage = strings.TrimSpace(streamErr.UpstreamMessage)
	}
	if value, ok := c.Get(OpsUpstreamErrorDetailKey); ok {
		streamErr.UpstreamDetail, _ = value.(string)
		streamErr.UpstreamDetail = strings.TrimSpace(streamErr.UpstreamDetail)
	}
	if value, ok := c.Get(OpsUpstreamErrorsKey); ok {
		if events, ok := value.([]*OpsUpstreamErrorEvent); ok {
			streamErr.UpstreamErrors = make([]*OpsUpstreamErrorEvent, 0, len(events))
			for _, event := range events {
				if event == nil {
					streamErr.UpstreamErrors = append(streamErr.UpstreamErrors, nil)
					continue
				}
				copyOfEvent := *event
				streamErr.UpstreamErrors = append(streamErr.UpstreamErrors, &copyOfEvent)
			}
		}
	}
}

func currentOpsFailureSkipMonitoring(c *gin.Context) bool {
	if c == nil {
		return false
	}
	if value, ok := c.Get(OpsSkipPassthroughKey); ok {
		if skip, _ := value.(bool); skip {
			return true
		}
	}
	if value, ok := c.Get(OpsUpstreamErrorsKey); ok {
		if events, ok := value.([]*OpsUpstreamErrorEvent); ok {
			for i := len(events) - 1; i >= 0; i-- {
				if events[i] != nil {
					return events[i].SkipMonitoring
				}
			}
		}
	}
	return false
}

// GetOpsStreamError 返回本请求记录的就地 SSE 错误（若有）。
func GetOpsStreamError(c *gin.Context) (OpsStreamError, bool) {
	if c == nil {
		return OpsStreamError{}, false
	}
	v, ok := c.Get(OpsStreamErrorKey)
	if !ok {
		return OpsStreamError{}, false
	}
	se, ok := v.(OpsStreamError)
	return se, ok
}

func GetOpsStreamErrors(c *gin.Context) []OpsStreamError {
	if c == nil {
		return nil
	}
	if value, ok := c.Get(OpsStreamErrorsKey); ok {
		if errorsForRequest, ok := value.([]OpsStreamError); ok && len(errorsForRequest) > 0 {
			return append([]OpsStreamError(nil), errorsForRequest...)
		}
	}
	if streamErr, ok := GetOpsStreamError(c); ok {
		return []OpsStreamError{streamErr}
	}
	return nil
}

// SetOpsUpstreamError is the exported wrapper for setOpsUpstreamError, used by
// handler-layer code (e.g. failover-exhausted paths) that needs to record the
// original upstream status code before mapping it to a client-facing code.
func SetOpsUpstreamError(c *gin.Context, upstreamStatusCode int, upstreamMessage, upstreamDetail string) {
	setOpsUpstreamError(c, upstreamStatusCode, upstreamMessage, upstreamDetail)
}

func setOpsUpstreamError(c *gin.Context, upstreamStatusCode int, upstreamMessage, upstreamDetail string) {
	if c == nil {
		return
	}
	if upstreamStatusCode > 0 {
		c.Set(OpsUpstreamStatusCodeKey, upstreamStatusCode)
	}
	if msg := strings.TrimSpace(upstreamMessage); msg != "" {
		c.Set(OpsUpstreamErrorMessageKey, msg)
	}
	if detail := strings.TrimSpace(upstreamDetail); detail != "" {
		c.Set(OpsUpstreamErrorDetailKey, detail)
	}
}

// OpsUpstreamErrorEvent describes one upstream error attempt during a single gateway request.
// It is stored in ops_error_logs.upstream_errors as a JSON array.
type OpsUpstreamErrorEvent struct {
	AtUnixMs int64 `json:"at_unix_ms,omitempty"`

	// Passthrough 表示本次请求是否命中“原样透传（仅替换认证）”分支。
	// 该字段用于排障与灰度评估；存入 JSON，不涉及 DB schema 变更。
	Passthrough bool `json:"passthrough,omitempty"`

	// Context
	Platform    string `json:"platform,omitempty"`
	AccountID   int64  `json:"account_id,omitempty"`
	AccountName string `json:"account_name,omitempty"`

	// Proxy attribution is an immutable, credential-free snapshot of the route
	// used by this attempt. ProxyID is null for direct and unknown routes;
	// ProxyName distinguishes direct/no_proxy from unknown.
	// Never add proxy URLs or credentials to this event.
	ProxyID   *int64 `json:"proxy_id"`
	ProxyName string `json:"proxy_name"`

	// DroppedEarlierAttempts is set on the oldest retained event when queue
	// bounds forced earlier attempts of the same request to be discarded.
	DroppedEarlierAttempts int `json:"dropped_earlier_attempts,omitempty"`

	// Outcome
	UpstreamStatusCode int    `json:"upstream_status_code,omitempty"`
	UpstreamRequestID  string `json:"upstream_request_id,omitempty"`

	// UpstreamURL is the actual upstream URL that was called (host + path, query/fragment stripped).
	// Helps debug 404/routing errors by showing which endpoint was targeted.
	UpstreamURL string `json:"upstream_url,omitempty"`

	// Best-effort upstream response capture (sanitized+trimmed).
	UpstreamResponseBody string `json:"upstream_response_body,omitempty"`

	// Kind: http_error | request_error | retry_exhausted | failover
	Kind string `json:"kind,omitempty"`
	// Stage/Scope/Reason distinguish credential acquisition from inference
	// without overloading upstream_status_code with a synthetic HTTP status.
	Stage  string `json:"stage,omitempty"`
	Scope  string `json:"scope,omitempty"`
	Reason string `json:"reason,omitempty"`

	Message string `json:"message,omitempty"`
	Detail  string `json:"detail,omitempty"`

	// ReportedHeaders are the request headers this attempt sent upstream that
	// were produced by header-override variables ({{user_id}} etc.), keyed by
	// lowercase header name. Only variable-driven headers are captured: static
	// override values may hold relay secrets and must never be logged here.
	ReportedHeaders map[string]string `json:"reported_headers,omitempty"`

	// SkipMonitoring is request-local rule state. It is intentionally excluded
	// from persisted attempt JSON. The logger consults it only when this event is
	// the final client-visible failure; recovered attempts remain provider-health
	// telemetry and do not count as failed requests.
	SkipMonitoring bool `json:"-"`
}

const (
	opsProxyNameDirect  = "direct/no_proxy"
	opsProxyNameUnknown = "unknown"
	// opsProxyNameUnnamed labels a managed proxy whose name is blank. The
	// proxies.name column is NOT NULL/non-empty, so this is a defensive value.
	opsProxyNameUnnamed = "proxy"
)

func appendOpsUpstreamError(c *gin.Context, ev OpsUpstreamErrorEvent) {
	if c == nil {
		return
	}
	if ev.AtUnixMs <= 0 {
		ev.AtUnixMs = time.Now().UnixMilli()
	}
	ev.Platform = strings.TrimSpace(ev.Platform)
	normalizeOpsUpstreamProxyAttribution(&ev)
	ev.UpstreamRequestID = strings.TrimSpace(ev.UpstreamRequestID)
	ev.UpstreamResponseBody = strings.TrimSpace(ev.UpstreamResponseBody)
	ev.Kind = strings.TrimSpace(ev.Kind)
	ev.Stage = strings.TrimSpace(ev.Stage)
	ev.Scope = strings.TrimSpace(ev.Scope)
	ev.Reason = strings.TrimSpace(ev.Reason)
	ev.UpstreamURL = strings.TrimSpace(ev.UpstreamURL)
	ev.Message = strings.TrimSpace(ev.Message)
	ev.Detail = strings.TrimSpace(ev.Detail)
	if ev.Message != "" {
		ev.Message = sanitizeUpstreamErrorMessage(ev.Message)
	}
	if ev.ReportedHeaders == nil && c.Request != nil {
		ev.ReportedHeaders = headerOverrideReportedHeaders(c.Request.Context(), ev.AccountID)
	}

	var existing []*OpsUpstreamErrorEvent
	if v, ok := c.Get(OpsUpstreamErrorsKey); ok {
		if arr, ok := v.([]*OpsUpstreamErrorEvent); ok {
			existing = arr
		}
	}

	evCopy := ev
	existing = append(existing, &evCopy)
	c.Set(OpsUpstreamErrorsKey, existing)

	checkSkipMonitoringForUpstreamEvent(c, &evCopy)
}

// opsUpstreamProxyAttribution derives both attribution fields from one
// decision so they can never disagree. The event is assembled at the failure
// site; forwarding code builds managed proxy routes from Proxy only when the
// binding ID is also set, so the same rule decides the label here:
//
//   - nil account                     -> (nil, unknown)
//   - no binding or no hydrated Proxy -> (nil, direct/no_proxy)
//   - hydrated Proxy without durable ID -> (nil, unknown): the transport did
//     use that proxy, but nothing durable identifies it
//   - otherwise                       -> (Proxy.ID, Proxy.Name or "proxy")
//
// Invariant: proxy_id == null implies proxy_name is one of the two sentinels.
func opsUpstreamProxyAttribution(account *Account) (*int64, string) {
	if account == nil {
		return nil, opsProxyNameUnknown
	}
	if account.ProxyID == nil || account.Proxy == nil {
		return nil, opsProxyNameDirect
	}
	if account.Proxy.ID <= 0 {
		return nil, opsProxyNameUnknown
	}
	proxyID := account.Proxy.ID
	name := strings.TrimSpace(account.Proxy.Name)
	if name == "" {
		name = opsProxyNameUnnamed
	}
	return &proxyID, name
}

func opsUpstreamProxyID(account *Account) *int64 {
	proxyID, _ := opsUpstreamProxyAttribution(account)
	return proxyID
}

func opsUpstreamProxyName(account *Account) string {
	_, name := opsUpstreamProxyAttribution(account)
	return name
}

// opsUpstreamWSProxyAttribution is the OpenAI WebSocket variant. The WS dialer
// sets an explicit proxy client only when the account has a usable managed
// proxy; otherwise coder/websocket falls back to http.DefaultClient, which
// honors HTTP_PROXY/HTTPS_PROXY/NO_PROXY. A missing managed proxy is therefore
// unknown, not direct.
func opsUpstreamWSProxyAttribution(account *Account) (*int64, string) {
	proxyID, name := opsUpstreamProxyAttribution(account)
	if proxyID == nil {
		return nil, opsProxyNameUnknown
	}
	return proxyID, name
}

func setUnknownOpsUpstreamProxy(ev *OpsUpstreamErrorEvent) {
	if ev == nil {
		return
	}
	ev.ProxyID = nil
	ev.ProxyName = opsProxyNameUnknown
}

// normalizeOpsUpstreamProxyAttribution makes legacy events explicit without
// pretending that the account's current proxy is historical evidence.
func normalizeOpsUpstreamProxyAttribution(ev *OpsUpstreamErrorEvent) {
	if ev == nil {
		return
	}
	if ev.ProxyID != nil && *ev.ProxyID <= 0 {
		// A non-positive ID never identifies a managed proxy.
		ev.ProxyID = nil
	}
	ev.ProxyName = strings.TrimSpace(ev.ProxyName)
	if ev.ProxyID != nil {
		if ev.ProxyName == "" {
			ev.ProxyName = opsProxyNameUnnamed
		}
		return
	}
	// Invariant: proxy_id == null implies a sentinel name. Any other name
	// without a durable ID is not historical evidence of a managed route.
	if ev.ProxyName != opsProxyNameDirect {
		setUnknownOpsUpstreamProxy(ev)
	}
}

// checkSkipMonitoringForUpstreamEvent snapshots whether this attempt matches a
// skip_monitoring passthrough rule. The final failure decides whether the
// request error is hidden; an intermediate recovered attempt cannot suppress a
// later client-visible failure.
func checkSkipMonitoringForUpstreamEvent(c *gin.Context, ev *OpsUpstreamErrorEvent) {
	if ev.UpstreamStatusCode == 0 {
		return
	}

	svc := getBoundErrorPassthroughService(c)
	if svc == nil {
		return
	}

	// Use the best available body representation for keyword matching.
	// Even when body is empty, MatchRule can still match rules that only
	// specify ErrorCodes (no Keywords), so we always call it.
	body := ev.Detail
	if body == "" {
		body = ev.Message
	}

	rule := svc.MatchRule(ev.Platform, ev.UpstreamStatusCode, []byte(body))
	if rule != nil && rule.SkipMonitoring {
		ev.SkipMonitoring = true
	}
}

func marshalOpsUpstreamErrors(events []*OpsUpstreamErrorEvent) *string {
	if len(events) == 0 {
		return nil
	}
	// Ensure we always store a valid JSON value.
	raw, err := json.Marshal(events)
	if err != nil || len(raw) == 0 {
		return nil
	}
	s := string(raw)
	return &s
}

func ParseOpsUpstreamErrors(raw string) ([]*OpsUpstreamErrorEvent, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return []*OpsUpstreamErrorEvent{}, nil
	}
	var out []*OpsUpstreamErrorEvent
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil, err
	}
	for _, ev := range out {
		normalizeOpsUpstreamProxyAttribution(ev)
	}
	return out, nil
}

// normalizeOpsUpstreamErrorsJSON materializes missing proxy attribution on
// stored JSON for detail reads. It edits only the attribution keys of events
// that lack them, so keys written by older struct versions and the original
// key order survive; nothing is re-marshaled through the current struct.
func normalizeOpsUpstreamErrorsJSON(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return raw, nil
	}
	if !gjson.Valid(raw) {
		return "", errors.New("upstream_errors is not valid JSON")
	}
	parsed := gjson.Parse(raw)
	if !parsed.IsArray() {
		return "", errors.New("upstream_errors is not a JSON array")
	}
	out := raw
	for i, ev := range parsed.Array() {
		if !ev.IsObject() {
			continue
		}
		prefix := strconv.Itoa(i) + "."
		proxyID := ev.Get("proxy_id")
		proxyName := strings.TrimSpace(ev.Get("proxy_name").String())
		hasValidID := proxyID.Exists() && proxyID.Type == gjson.Number && proxyID.Int() > 0
		var err error
		switch {
		case hasValidID:
			if proxyName == "" {
				out, err = sjson.Set(out, prefix+"proxy_name", opsProxyNameUnnamed)
			}
		case proxyName == opsProxyNameDirect:
			if !proxyID.Exists() || proxyID.Type != gjson.Null {
				out, err = sjson.Set(out, prefix+"proxy_id", nil)
			}
		default:
			if out, err = sjson.Set(out, prefix+"proxy_id", nil); err == nil {
				out, err = sjson.Set(out, prefix+"proxy_name", opsProxyNameUnknown)
			}
		}
		if err != nil {
			return "", err
		}
	}
	return out, nil
}

// safeUpstreamURL returns scheme + host + path from a URL, stripping query/fragment
// to avoid leaking sensitive query parameters (e.g. OAuth tokens).
func safeUpstreamURL(rawURL string) string {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return ""
	}
	if idx := strings.IndexByte(rawURL, '?'); idx >= 0 {
		rawURL = rawURL[:idx]
	}
	if idx := strings.IndexByte(rawURL, '#'); idx >= 0 {
		rawURL = rawURL[:idx]
	}
	return rawURL
}
