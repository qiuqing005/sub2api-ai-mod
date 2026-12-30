package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai_compat"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openaivideo"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

// Forward forwards request to OpenAI API
func (s *OpenAIGatewayService) Forward(ctx context.Context, c *gin.Context, account *Account, body []byte) (*OpenAIForwardResult, error) {
	return s.ForwardWithStreamCommit(ctx, c, account, body, nil)
}

// ForwardWithStreamCommit runs onCommit synchronously after the first visible
// HTTP Responses flush, when neither a reset nor an account switch can replay.
func (s *OpenAIGatewayService) ForwardWithStreamCommit(ctx context.Context, c *gin.Context, account *Account, body []byte, onCommit func()) (*OpenAIForwardResult, error) {
	return s.ForwardWithIngress(ctx, c, account, body, onCommit, nil)
}

// ForwardWithIngress copies read-only routing fields, never a patched view.
func (s *OpenAIGatewayService) ForwardWithIngress(ctx context.Context, c *gin.Context, account *Account, body []byte, onCommit func(), fields *OpenAIResponsesIngress) (*OpenAIForwardResult, error) {
	if c != nil && fields != nil && UsageInspectionEnabled() {
		t := requestTimeline(c)
		hit := fields.rustScanHit
		t.mu.Lock()
		t.rustScan = &hit
		t.mu.Unlock()
	}
	BeginOpsGatewayLatencyObservation(c)
	if openaivideo.File(ctx) != nil {
		return s.forwardOpenAICodexVideoRead(ctx, c, account, body)
	}
	ingress := body
	beginUpstreamResponseModelObservation(c)
	ClearActualOpenAIUpstreamEndpoint(c)
	if account.UsesOpenAIRawRelay() {
		return s.forwardOpenAIRawRelay(ctx, c, account, body)
	}
	if shouldForwardOpenAIResponsesViaRawChatCompletions(account) {
		SetActualOpenAIUpstreamEndpoint(c, "/v1/chat/completions")
	}
	if account.IsOpenAI() {
		var requested string
		if fields != nil && fields.ModelValid && fields.view.matches(body) {
			requested = fields.Model
		} else {
			requested = gjson.GetBytes(body, "model").String()
		}
		compact := isOpenAIResponsesCompactPath(c) && !shouldForwardOpenAIResponsesViaRawChatCompletions(account)
		model := resolveOpenAIAccountUpstreamModelForRequest(account, requested, compact)
		if compact {
			if fallback := s.resolveOpenAICompactFallbackModel(account, requested); fallback != "" {
				model = fallback
			}
		}
		normalized, err := normalizeGPT63ResponsesRequest(body, model)
		if err != nil {
			if StopOpenAICompactSSEKeepaliveCommitted(c) || (c.Writer.Written() && strings.HasPrefix(c.Writer.Header().Get("Content-Type"), "text/event-stream")) {
				MarkResponseCommitted(c)
				writeOpenAICompactSSEFailureMessage(c, http.StatusBadRequest, "invalid_request_error", err.Error())
			} else {
				writeOpenAIResponsesFallbackError(c, http.StatusBadRequest, "invalid_request_error", err.Error())
			}
			return nil, err
		}
		body = normalized
	}
	filteredBody, filterErr := filterOpenAIResponsesNoneReasoningEffort(account, body, fields)
	if filterErr != nil {
		return nil, filterErr
	}
	body = filteredBody
	clearGrokResponsesClientToolMapping(c)
	clearOpenAIResponsesClientToolMapping(c)
	clearOpenAIResponsesNamespaceNames(c)
	setCodexToolNameReverse(c, nil)
	if fields != nil && fields.view.matches(body) {
		rememberOpenAIInstructionsRaw(c, fields.view.InstructionsRaw)
	} else {
		rememberOpenAIResponsesClientInstructions(c, body)
	}
	if _, err := s.prepareCodexAccountIdentitySource(ctx, c, account); err != nil {
		return nil, err
	}
	// 时区投影必须抢在任何规范化之前：上游 #7066 会从 input item 删掉
	// internal_chat_message_metadata_passthrough（ChatGPT 拒收该字段），而本改写正是
	// 靠它的 create_time 定位消息时刻、靠 content_item_kinds 判定哪段是 environment_context。
	// 删掉之后再改写只会静默退化成 no-op。放在 prepareCodexAccountIdentitySource 之后是
	// 因为双开判定读的就是它准备的身份来源。
	// 各 builder 里的同名调用保留：图片等路径不经过 Forward；重复执行是幂等的
	// （证据已被删 → no-op；未被删 → 值已是目标时区，next == text.Raw）。
	body = rewriteCodexEnvironmentTimezone(c, account, body)
	startTime := time.Now()
	// 固定渠道映射后的请求级 canonical body；账号 normalize/strip 不得改写跨 failover hint。
	canonicalImageIntentBody := body

	restrictionResult := s.detectCodexClientRestriction(c, account, body)
	apiKeyID := getAPIKeyIDFromContext(c)
	wsDecision := s.getOpenAIWSProtocolResolver().Resolve(account)
	// 仅允许 WS 入站请求走 WS 上游，避免出现 HTTP -> WS 协议混用。
	wsDecision = resolveOpenAIWSDecisionByClientTransport(wsDecision, GetOpenAIClientTransport(c))
	// 执行作用域必须取自客户端原始身份：后面的账号 namespace 改写与指纹收敛会改掉
	// 请求体里的 client_metadata / prompt_cache_key，用改写后的值取键会让不同会话
	// 落到同一个键，也会与 WS 接入路径按原始报文算出的键对不上。
	// 仅在真正走 WSv2 上游时解析作用域，避免 HTTP 路径反复扫描大请求体。
	var wsExecutionScope string
	if wsDecision.Transport == OpenAIUpstreamTransportResponsesWebsocketV2 {
		wsExecutionScope, _ = resolveOpenAIWSExecutionScope(c, body, apiKeyID)
	}
	logCodexCLIOnlyDetection(ctx, c, account, apiKeyID, restrictionResult, body)
	if restrictionResult.Enabled && !restrictionResult.Matched {
		MarkOpsClientBusinessLimited(c, OpsClientBusinessLimitedReasonLocalPolicyDenied)
		c.JSON(http.StatusForbidden, gin.H{
			"error": gin.H{
				"type":    "forbidden_error",
				"message": CodexClientRestrictionMessage(restrictionResult),
			},
		})
		return nil, errors.New("codex_cli_only restriction: only codex official clients are allowed")
	}

	normalizedBody, normalized, err := normalizeOpenAICodexCompactReasoningEffortForAccount(c, account, body)
	if err != nil {
		return nil, err
	}
	if normalized {
		body = normalizedBody
	}
	bodyValidated := isOpenAIRequestBodyJSONValidated(c)
	var requestView openAIRequestView
	if fields != nil && fields.view.matches(body) && bodyValidated && account.UsesOpenAICodexProtocol() {
		requestView = fields.view
	} else if len(body) >= largeOpenAIRequestBytes && account.UsesOpenAICodexProtocol() &&
		parseRawJSONView(body).IsObject() && (bodyValidated || gjson.ValidBytes(body)) {
		requestView = newOpenAIRequestView(body)
		bodyValidated = true
	}
	if !requestView.matches(body) || requestView.hasLegacyIngress {
		legacyIngressBody, legacyIngressChanged, legacyIngressErr := normalizeOpenAIResponsesLegacyIngressValidated(s.cfg, body, bodyValidated)
		if legacyIngressErr != nil {
			return nil, legacyIngressErr
		}
		if legacyIngressChanged {
			body = legacyIngressBody
		}
	}
	if account.IsOpenAI() {
		cleaned, _, cleanErr := dropOpenAIPlaceholderTools(body)
		if cleanErr != nil {
			return nil, cleanErr
		}
		body = cleaned
	}
	// 在分流到 passthrough / Codex transform / 原生 ChatCompletions 之前统一修正
	// 显式为 null 的工具 Schema type，否则 upstream 的 400 会被归一成可重试的 502，
	// 同一份坏定义在账号池里反复重放。
	if sanitizedToolBody, toolSchemaSanitized, toolSchemaErr := sanitizeOpenAIResponsesToolSchemasForPlatform(body, account.Platform); toolSchemaErr != nil {
		return nil, toolSchemaErr
	} else if toolSchemaSanitized {
		body = sanitizedToolBody
	}
	if account.TargetsChatGPTCodexUpstream() && (!requestView.matches(body) || requestView.hasSamplingOrMode) {
		reasoningBody, reasoningChanged, reasoningErr := normalizeOpenAIResponsesReasoningMode(body, account.GetMappedModel(gjson.GetBytes(body, "model").String()))
		if reasoningErr != nil {
			return nil, fmt.Errorf("normalize OpenAI Responses reasoning.mode: %w", reasoningErr)
		}
		if reasoningChanged {
			body = reasoningBody
		}
	}
	responsesLite := account.IsOpenAI() && isOpenAIResponsesLiteHeader(c.GetHeader(responsesLiteHeader))
	if responsesLite {
		liteBody, changed, liteErr := normalizeOpenAIResponsesLitePayloadForAccount(body, account)
		if liteErr != nil {
			param := "tools"
			var validationErr *openAIResponsesLiteValidationError
			if errors.As(liteErr, &validationErr) {
				param = validationErr.param
			}
			setOpsUpstreamError(c, http.StatusBadRequest, liteErr.Error(), "")
			c.JSON(http.StatusBadRequest, gin.H{"error": gin.H{
				"type": "invalid_request_error", "message": liteErr.Error(), "param": param,
			}})
			return nil, liteErr
		}
		if changed {
			body = liteBody
		}
	}
	passthroughEnabled := account.IsOpenAIPassthroughEnabled()
	compactPath := isOpenAIResponsesCompactPath(c)
	if shouldFlattenOpenAIResponsesNamespaces(account, wsDecision.Transport, passthroughEnabled, compactPath) {
		body, err = flattenOpenAIResponsesNamespaces(c, body)
		if err != nil {
			setOpsUpstreamError(c, http.StatusBadRequest, err.Error(), "")
			c.JSON(http.StatusBadRequest, gin.H{"error": gin.H{
				"type": "invalid_request_error", "message": err.Error(), "param": "tools",
			}})
			return nil, err
		}
	}
	if shouldStripOpenAIResponsesInputNamespaces(account, wsDecision.Transport, passthroughEnabled) &&
		bytes.Contains(body, openAIResponsesNamespaceFieldBytes) {
		keepToolCallNamespaces := shouldKeepOpenAIResponsesToolCallNamespaces(
			account, wsDecision.Transport, passthroughEnabled, compactPath, body,
		)
		keepExternalMessageNamespaces := shouldKeepOpenAIResponsesExternalMessageNamespaces(
			account, wsDecision.Transport, passthroughEnabled, compactPath,
		)
		body, err = stripOpenAIResponsesInputNamespacesWithOptions(body, openAIResponsesInputNamespaceStripOptions{
			keepToolCallNamespaces:        keepToolCallNamespaces,
			keepExternalMessageNamespaces: keepExternalMessageNamespaces,
		})
		if err != nil {
			setOpsUpstreamError(c, http.StatusBadRequest, err.Error(), "")
			c.JSON(http.StatusBadRequest, gin.H{"error": gin.H{
				"type": "invalid_request_error", "message": err.Error(), "param": "input",
			}})
			return nil, err
		}
	}

	nativeCNResponses := account.UsesNativeCNResponses()
	nativeDeepSeekResponses := account.Platform == PlatformDeepseek && nativeCNResponses
	if nativeDeepSeekResponses && account.Type == AccountTypeAPIKey && !compactPath &&
		needsOpenAIResponsesClientToolAdaptation(body) {
		adaptedBody, mapping, adaptErr := adaptOpenAIResponsesClientTools(body)
		if adaptErr != nil {
			return nil, fmt.Errorf("adapt DeepSeek Responses client tools: %w", adaptErr)
		}
		body = adaptedBody
		setOpenAIResponsesClientToolMapping(c, mapping)
	}
	// OpenCode Go's native Responses upstream accepts function-shaped tools but
	// rejects Codex client-only type="custom" tools. Adapt before the common
	// routing split so both normal Responses forwarding and passthrough use the
	// same wire-compatible body and response mapping.
	if shouldAdaptOpenCodeGoResponsesClientTools(account, body, compactPath) {
		adaptedBody, mapping, adaptErr := adaptOpenAIResponsesClientTools(body)
		if adaptErr != nil {
			return nil, fmt.Errorf("adapt OpenCode Go Responses client tools: %w", adaptErr)
		}
		body = adaptedBody
		setOpenAIResponsesClientToolMapping(c, mapping)
	}
	if sanitizedBody, sanitizeErr := sanitizeOpenCodeGoResponsesUnsupportedFields(account, body); sanitizeErr != nil {
		return nil, fmt.Errorf("sanitize OpenCode Go Responses body: %w", sanitizeErr)
	} else {
		body = sanitizedBody
	}

	originalBody := body
	if !requestView.matches(body) {
		requestView = newOpenAIRequestView(body)
	}
	rememberOpenCodeInboundSessionFromView(c, requestView)
	reqModel, reqStream, promptCacheKey := requestView.Model, requestView.Stream, requestView.PromptCacheKey
	originalModel := reqModel

	if account.Platform == PlatformGrok {
		return s.forwardGrokResponses(ctx, c, account, body, originalModel, reqStream, startTime)
	}

	if account.IsOpenAIApiKey() {
		apiKeyBodyChanged := false
		if !responsesLite && requestView.HasParallelToolCalls {
			if normalized, changed, normalizeErr := normalizeOpenAIParallelToolCallsWithoutTools(body, responsesLite); normalizeErr != nil {
				return nil, normalizeErr
			} else if changed {
				body = normalized
				originalBody = normalized
				apiKeyBodyChanged = true
			}
		}
		if compactPath || requestView.StoreIsFalse {
			if normalized, changed, normalizeErr := normalizeOpenAIAPIKeyStoreFalseReasoningReplay(body, compactPath); normalizeErr != nil {
				return nil, normalizeErr
			} else if changed {
				body = normalized
				originalBody = normalized
				apiKeyBodyChanged = true
			}
		}
		if apiKeyBodyChanged {
			requestView = newOpenAIRequestView(body)
			reqModel, reqStream, promptCacheKey = requestView.Model, requestView.Stream, requestView.PromptCacheKey
			originalModel = reqModel
		}
	}

	// 上游协议统一由 resolveUpstreamProtocol 判定（按模型分流时带上游模型目录）。OpenAI API Key 账号只会落到
	// Responses / Chat Completions，上面的归一化对两条路径都生效。
	routingModel := upstreamRoutingModel(account, body, "")
	if account.IsOpenCodeGo() && IsOpenCodeUnsupportedModel(routingModel) {
		return nil, writeOpenCodeUnsupportedModelError(c, false, routingModel)
	}
	switch s.resolveUpstreamProtocolFor(ctx, account, APIProtocolResponses, routingModel) {
	case APIProtocolAnthropic:
		// Responses 客户端 × Anthropic 上游：转成 Anthropic 请求走原生端点。不能落到
		// raw-CC 分支——其 URL 构造会把 anthropic base 当 CC base 用。
		// 账号映射未命中时以去除首尾空白的请求模型兜底，计费名与上游模型名一致。
		return s.forwardResponsesViaNativeAnthropic(ctx, c, account, body, reqModel)
	case APIProtocolChatCompletions:
		return s.forwardResponsesViaRawChatCompletions(ctx, c, account, body, startTime)
	}
	SetActualOpenAIUpstreamEndpoint(c, openAIResponsesUpstreamEndpoint)
	var toolMemory bool
	if account.IsOpenAI() && (account.IsOpenAIApiKey() || account.TargetsChatGPTCodexUpstream()) {
		if shouldNormalizeOpenAIResponsesReasoningContentReplay(account) {
			normalizedReasoningBody, reasoningChanged, reasoningErr := normalizeOpenAIResponsesReasoningReplay(body, requestView.Input, fields)
			if reasoningErr != nil {
				return nil, fmt.Errorf("normalize OpenAI Responses reasoning content replay: %w", reasoningErr)
			}
			if reasoningChanged {
				body = normalizedReasoningBody
				originalBody = normalizedReasoningBody
				requestView = newOpenAIRequestView(normalizedReasoningBody)
				reqModel, reqStream, promptCacheKey = requestView.Model, requestView.Stream, requestView.PromptCacheKey
				originalModel = reqModel
			}
		}
		// Keep smaller isolated requests on the original path. A full 8 MiB
		// tool result can now stay borrowed even when it contains escapes.
		toolMemory = len(body) >= segmentMinBytes && account.Type == AccountTypeOAuth && extensionEnabled(extToolMemory) &&
			bodyValidated && requestView.streamIsTrue && !compactPath && !responsesLite &&
			wsDecision.Transport != OpenAIUpstreamTransportResponsesWebsocketV2 && requestView.matches(ingress) &&
			(requestView.toolEnvelope || bytes.Contains(body, []byte(`"function_call_output"`))) &&
			(len(body) >= segmentToolStandaloneMin || httputil.HasOtherBodyReservations(ctx))
		sanitizedBody, changed, sanitizeErr := sanitizeOpenAIResponsesInputIDsWithIngress(body, requestView.Input, toolMemory, fields)
		if sanitizeErr != nil {
			return nil, fmt.Errorf("sanitize OpenAI Responses input item IDs: %w", sanitizeErr)
		}
		if changed {
			body = sanitizedBody
			originalBody = sanitizedBody
			requestView = newOpenAIRequestView(sanitizedBody)
			reqModel, reqStream, promptCacheKey = requestView.Model, requestView.Stream, requestView.PromptCacheKey
			originalModel = reqModel
		}
	}

	compatMessagesBridge := isOpenAICompatMessagesBridgePromptCacheKey(requestView.PromptCacheKey) ||
		bytes.Contains(body, []byte(openAICompatClaudeCodeTodoGuardMarker))
	setOpenAICompatMessagesBridgeContext(c, compatMessagesBridge && !codexDeviceWireProfileEnabled(c, account))

	isCodexCLI := openai.IsCodexOfficialClientByHeaders(c.GetHeader("User-Agent"), c.GetHeader("originator")) || (s.cfg != nil && s.cfg.Gateway.ForceCodexCLI)
	codexImageGenerationExplicitToolPolicy := codexImageGenerationExplicitToolPolicyAllow
	if isCodexCLI {
		codexImageGenerationExplicitToolPolicy = account.CodexImageGenerationExplicitToolPolicy()
	}
	if c != nil {
		c.Set("openai_ws_transport_decision", string(wsDecision.Transport))
		c.Set("openai_ws_transport_reason", wsDecision.Reason)
	}
	if wsDecision.Transport == OpenAIUpstreamTransportResponsesWebsocketV2 {
		logOpenAIWSModeDebug(
			"selected account_id=%d account_type=%s transport=%s reason=%s model=%s stream=%v",
			account.ID,
			account.Type,
			normalizeOpenAIWSLogValue(string(wsDecision.Transport)),
			normalizeOpenAIWSLogValue(wsDecision.Reason),
			reqModel,
			reqStream,
		)
	}
	// 当前仅支持 WSv2；WSv1 命中时直接返回错误，避免出现“配置可开但行为不确定”。
	if wsDecision.Transport == OpenAIUpstreamTransportResponsesWebsocket {
		if c != nil {
			MarkOpsClientBusinessLimited(c, OpsClientBusinessLimitedReasonLocalFeatureGate)
			c.JSON(http.StatusBadRequest, gin.H{
				"error": gin.H{
					"type":    "invalid_request_error",
					"message": "OpenAI WSv1 is temporarily unsupported. Please enable responses_websockets_v2.",
				},
			})
		}
		return nil, errors.New("openai ws v1 is temporarily unsupported; use ws v2")
	}
	if passthroughEnabled {
		attemptImageIntentInvalidated := false
		if isCodexCLI && codexImageGenerationExplicitToolPolicy == codexImageGenerationExplicitToolPolicyStrip {
			strippedBody, changed, stripErr := stripOpenAIImageGenerationToolsFromRawPayload(body)
			if stripErr != nil {
				return nil, stripErr
			}
			if changed {
				body = strippedBody
				originalBody = strippedBody
				attemptImageIntentInvalidated = true
				logger.LegacyPrintf("service.openai_gateway", "[OpenAI] Stripped /responses image_generation tool for Codex client by account policy")
			}
		}
		// 透传分支只需要轻量提取字段，避免热路径全量 Unmarshal。
		mappedModel := account.GetMappedModel(reqModel)
		reasoningEffort := extractOpenAIReasoningEffortFromView(requestView, mappedModel)
		// 国产模型默认 effort 补充：也要用 mappedModel 判定是否是 passback-required 上游。
		reasoningEffort = ApplyThinkingEnabledFallback(reasoningEffort, body, mappedModel)
		return s.forwardOpenAIPassthrough(
			ctx,
			c,
			account,
			originalBody,
			canonicalImageIntentBody,
			reqModel,
			attemptImageIntentInvalidated,
			reasoningEffort,
			reqStream,
			startTime,
		)
	}

	bodyModified := false
	clientPromptCacheKey := promptCacheKey
	var reqBody map[string]any
	var mirrorOAuthPatches bool
	var segmentAttempted, segmentCandidate bool
	var historyCtx context.Context
	releaseHistory := func() {}
	defer func() { releaseHistory() }()
	largeOAuthHTTP := account.UsesOpenAICodexProtocol() && len(body) >= largeOpenAIRequestBytes && wsDecision.Transport != OpenAIUpstreamTransportResponsesWebsocketV2
	var segmentStats codexSegmentObservation
	if account.IsOpenAIOAuthLike() && wsDecision.Transport != OpenAIUpstreamTransportResponsesWebsocketV2 {
		segmentStats = newCodexSegmentObservation(account, len(body), requestView.toolEnvelope, toolMemory)
		defer segmentStats.finish(nil)
	}
	decodeView := func() (map[string]any, error) {
		if largeOAuthHTTP {
			if historyCtx != nil {
				return decodeOpenAIHistoryFields(historyCtx, requestView.body, false, false)
			}
			return decodeOpenAIHTTPHistory(requestView.body)
		}
		return requestView.Decode(c)
	}
	// Each patched body supersedes the previous one, so this attempt holds only
	// the live output's budget, returned when Forward ends rather than retained
	// across failover attempts until the handler returns.
	releasePatchedBodyMemory := func() {}
	defer func() { releasePatchedBodyMemory() }()
	flushPatches := func() error {
		if !requestView.HasPatches() {
			return nil
		}
		patchCtx, releasePatch := httputil.WithRequestBodyMemoryScope(ctx)
		apply := requestView.ApplyPatches
		if segmentAttempted {
			apply = requestView.applySegmentPatches
		}
		patchedBody, patchErr := apply(patchCtx)
		if patchErr == nil {
			releasePatchedBodyMemory()
			releasePatchedBodyMemory = releasePatch
			body = patchedBody
			requestView = newOpenAIRequestView(body)
			reqBody = nil
			bodyModified = false
			return nil
		}
		releasePatch()
		if errors.Is(patchErr, httputil.ErrRequestBodyMemoryBudget) {
			if segmentAttempted {
				segmentStats.result, segmentStats.reason = codexFailure, "budget"
			}
			return patchErr
		}
		// Raw edits cannot express this patch set. Replay it on the decoded
		// body so the map-based fallback still applies every edit.
		if reqBody == nil {
			decoded, decodeErr := decodeView()
			if decodeErr != nil {
				return decodeErr
			}
			reqBody = decoded
		}
		requestView.MovePatchesTo(reqBody)
		return nil
	}
	ensureReqBody := func() (map[string]any, error) {
		if mirrorOAuthPatches && reqBody != nil {
			return reqBody, nil
		}
		if err := flushPatches(); err != nil {
			return nil, err
		}
		if reqBody != nil {
			return reqBody, nil
		}
		decoded, decodeErr := decodeView()
		if decodeErr != nil {
			return nil, decodeErr
		}
		reqBody = decoded
		return reqBody, nil
	}
	markPatchSet := func(path string, value any) {
		bodyModified = true
		if reqBody != nil && (requestView.patchesDisabled || mirrorOAuthPatches) {
			setOpenAIRequestMapPath(reqBody, path, value)
		}
		requestView.MarkPatchSet(path, value)
	}
	markPatchDelete := func(path string) {
		bodyModified = true
		if reqBody != nil && (requestView.patchesDisabled || mirrorOAuthPatches) {
			deleteOpenAIRequestMapPath(reqBody, path)
		}
		requestView.MarkPatchDelete(path)
	}
	disablePatch := func() {
		requestView.DisablePatches()
	}
	markDecodedModified := func() {
		bodyModified = true
		disablePatch()
	}

	apiKey := getAPIKeyFromContext(c)
	imageGenerationAllowed := GroupAllowsImageGeneration(nil)
	if apiKey != nil {
		imageGenerationAllowed = GroupAllowsImageGeneration(apiKey.Group)
	}
	codexImageGenerationBridgeEnabled := isCodexCLI &&
		!isOpenAIResponsesLiteHeader(c.GetHeader(responsesLiteHeader)) &&
		imageGenerationAllowed &&
		codexImageGenerationExplicitToolPolicy != codexImageGenerationExplicitToolPolicyStrip &&
		s.isCodexImageGenerationBridgeEnabled(ctx, account, apiKey)
	var imageIntent bool
	canonicalImageIntent := resolveOpenAIImageIntentHint(c, reqModel, canonicalImageIntentBody, IsImageGenerationIntent)
	if isCodexCLI && codexImageGenerationExplicitToolPolicy == codexImageGenerationExplicitToolPolicyStrip {
		decoded, decodeErr := ensureReqBody()
		if decodeErr != nil {
			return nil, decodeErr
		}
		if stripOpenAIImageGenerationTools(decoded) {
			markDecodedModified()
			logger.LegacyPrintf("service.openai_gateway", "[OpenAI] Stripped /responses image_generation tool for Codex client by account policy")
		}
		imageIntent = IsImageGenerationIntentMap(openAIResponsesEndpoint, reqModel, decoded)
	} else {
		imageIntent = canonicalImageIntent
	}
	if imageIntent && !imageGenerationAllowed {
		MarkOpsClientBusinessLimited(c, OpsClientBusinessLimitedReasonLocalFeatureGate)
		c.JSON(http.StatusForbidden, gin.H{"error": gin.H{"type": "permission_error", "message": ImageGenerationPermissionMessage()}})
		return nil, errors.New("image generation disabled for group")
	}

	isCompactRequest := compactPath
	requestedModel := reqModel
	billingModel, upstreamModel := resolveOpenAIForwardMappedModels(account, requestedModel, isCompactRequest)
	if isCompactRequest {
		if compactModel := s.resolveOpenAICompactFallbackModel(account, requestedModel); compactModel != "" {
			upstreamModel = compactModel
		}
	}
	// 真实 Codex Lite 不发 instructions，基础提示在 input 的 developer 消息里，补一份就和真客户端分家。
	// 只对双开账号上的官方客户端，且渠道与账号都没改写模型（真客户端只为自己请求的模型选 Lite；
	// 映射后的上游是否接受无 instructions 的 Lite 体离线无法核实；handler 在渠道映射前把原模型记在
	// ctxkey.Model）。以下照旧补：出站会摘掉 Lite 头的（OAuth 落到 gpt-5.5，见
	// applyMappedGPT55LiteCompatibility；image-only 模型会被改写成主模型）；/responses/compact。
	// 原生 v2 压缩回合与普通 Lite 轮次同形，首发不补（会话形态不切换、前缀缓存不断）；它失败后换
	// 兜底模型重试（兜底默认 gpt-5.5，出站摘 Lite 头），重试体用 liteFallbackInstructions 补回。
	deviceWireProfile := codexDeviceWireProfileEnabled(c, account)
	clientModel, _ := c.Request.Context().Value(ctxkey.Model).(string)
	realCodexLite := isCodexCLI && deviceWireProfile &&
		isOpenAIResponsesLiteHeader(c.GetHeader(responsesLiteHeader)) &&
		gjson.GetBytes(body, "input.0.type").String() == "additional_tools" &&
		(clientModel == "" || clientModel == requestedModel) &&
		upstreamModel == requestedModel &&
		(!account.IsOpenAIOAuthLike() || upstreamModel != "gpt-5.5") &&
		!isOpenAIImageGenerationModel(upstreamModel) &&
		!isCompactRequest
	synthesize := requestView.InstructionsEmpty && account.UsesOpenAICodexProtocol() && !compatMessagesBridge && !nativeCNResponses
	cacheableDefault := synthesize && !realCodexLite && !isCompactRequest && usesCacheableCodexDeveloperPrefix(upstreamModel)
	liteFallbackInstructions := ""
	if synthesize && !cacheableDefault {
		if realCodexLite {
			liteFallbackInstructions = defaultCodexSynthInstructions(upstreamModel)
		} else {
			markPatchSet("instructions", defaultCodexSynthInstructions(upstreamModel))
		}
	}
	if billingModel != requestedModel {
		logger.LegacyPrintf("service.openai_gateway", "[OpenAI] Model mapping applied: %s -> %s (account: %s, isCodexCLI: %v)", requestedModel, billingModel, account.Name, isCodexCLI)
	}
	reqModel = billingModel
	if upstreamModel != requestedModel {
		markPatchSet("model", upstreamModel)
	}
	if upstreamModel != billingModel {
		if isCompactRequest {
			logger.LegacyPrintf("service.openai_gateway", "[OpenAI] Compact model mapping applied: %s -> %s (account: %s, isCodexCLI: %v)", requestedModel, upstreamModel, account.Name, isCodexCLI)
		} else {
			logger.LegacyPrintf("service.openai_gateway", "[OpenAI] Upstream model resolved: %s -> %s (account: %s, type: %s, isCodexCLI: %v)", billingModel, upstreamModel, account.Name, account.Type, isCodexCLI)
		}
	}
	if requestView.ReasoningEffort == "minimal" {
		markPatchSet("reasoning.effort", "none")
		logger.LegacyPrintf("service.openai_gateway", "[OpenAI] Normalized reasoning.effort: minimal -> none (account: %s)", account.Name)
	}
	// A synthesized developer message needs the same strict input checks as
	// scalar patches, but must run before the OAuth transform sees the tree.
	prepareSegments := func(prefix bool) error {
		allowTools := largeOAuthHTTP && toolMemory && requestView.matches(ingress)
		if !largeOAuthHTTP || (requestView.toolEnvelope && !allowTools) || isCompactRequest || compatMessagesBridge || responsesLite ||
			deviceWireProfile || imageIntent || reqBody != nil || !segmentedResponsesEnabled(account, len(body)) ||
			!requestView.canSegmentEdits(prefix) || (!prefix && !requestView.HasPatches() && requestView.StoreIsFalse) ||
			s.pluginManager.ShouldRouteOpenAIOAuth(account) || c.GetBool(openAINativeCompactionV2Key) ||
			openAIResponsesRequestPathSuffix(c) != "" || openAIImagesWireTarget(ctx) != "" {
			return nil
		}
		segmentAttempted = segmentCodecAvailable
		if !segmentAttempted {
			return nil
		}
		historyCtx, releaseHistory = httputil.WithRequestBodyMemoryScope(ctx)
		start := time.Now()
		decoded, eligible, err := prepareOpenAISegmentCandidate(historyCtx, requestView.body, allowTools, prefix)
		segmentStats.elapsed += time.Since(start)
		if err != nil {
			if errors.Is(err, httputil.ErrRequestBodyMemoryBudget) {
				segmentStats.result, segmentStats.reason = codexFailure, "budget"
			}
			return err
		}
		if decoded == nil {
			// Drop any partial strict decode before the compatibility decoder runs.
			releaseHistory()
			historyCtx, releaseHistory = httputil.WithRequestBodyMemoryScope(ctx)
			segmentStats.result, segmentStats.reason = codexFallback, "strict_decode"
			return nil
		}
		// The strict decoder ruled out duplicate names and invalid UTF-8.
		// Keep its tree even on a shape miss to avoid decoding history twice.
		segmentCandidate, mirrorOAuthPatches, reqBody = eligible, true, decoded
		if eligible {
			segmentStats.result, segmentStats.reason = codexFallback, "late_edit"
		}
		for _, p := range requestView.patches {
			reqBody[p.path] = p.value
		}
		if !eligible && requestView.HasPatches() {
			if err := flushPatches(); err != nil {
				return err
			}
			reqBody = decoded
		}
		return nil
	}
	if cacheableDefault {
		if !codexImageGenerationBridgeEnabled {
			if err := prepareSegments(true); err != nil {
				return nil, err
			}
		}
		decoded, decodeErr := ensureReqBody()
		if decodeErr != nil {
			return nil, decodeErr
		}
		if applyCacheableCodexDefault(decoded, upstreamModel) {
			if segmentCandidate {
				bodyModified = true
			} else {
				markDecodedModified()
			}
		}
	}
	if requestView.TextFormatType == "json_schema" || requestView.ResponseFormatType == "json_schema" {
		decoded, decodeErr := ensureReqBody()
		if decodeErr != nil {
			return nil, decodeErr
		}
		if normalizeOpenAIResponseFormatSchemas(decoded) {
			markDecodedModified()
			logger.LegacyPrintf("service.openai_gateway", "[OpenAI] Normalized Responses JSON schema compatibility")
		}
	}

	imageIntent = imageIntent || IsImageGenerationIntent(openAIResponsesEndpoint, reqModel, nil) || isOpenAIImageGenerationModel(upstreamModel)
	if imageIntent && !imageGenerationAllowed {
		MarkOpsClientBusinessLimited(c, OpsClientBusinessLimitedReasonLocalFeatureGate)
		c.JSON(http.StatusForbidden, gin.H{"error": gin.H{"type": "permission_error", "message": ImageGenerationPermissionMessage()}})
		return nil, errors.New("image generation disabled for group")
	}

	// /responses/compact 是会话压缩请求：上游不接受 tool_choice（400 unknown_parameter），
	// 注入 image_generation 工具也没有意义，整块豁免。
	if imageGenerationAllowed && !isCompactRequest && (codexImageGenerationBridgeEnabled || isOpenAIImageGenerationModel(requestView.Model) || openAIRequestBodyImageGenerationToolNeedsNormalization(body) || isOpenAIImageGenerationModel(upstreamModel)) {
		decoded, decodeErr := ensureReqBody()
		if decodeErr != nil {
			return nil, decodeErr
		}
		if codexImageGenerationBridgeEnabled && ensureOpenAIResponsesImageGenerationTool(decoded) {
			markDecodedModified()
			logger.LegacyPrintf("service.openai_gateway", "[OpenAI] Injected /responses image_generation tool for Codex client")
		}
		if codexImageGenerationBridgeEnabled && ensureOpenAIResponsesImageGenerationToolChoiceAuto(decoded) {
			markDecodedModified()
			logger.LegacyPrintf("service.openai_gateway", "[OpenAI] Set /responses image_generation tool_choice=auto for Codex client")
		}
		if normalizeOpenAIResponsesImageGenerationTools(decoded) {
			markDecodedModified()
			logger.LegacyPrintf("service.openai_gateway", "[OpenAI] Normalized /responses image_generation tool payload")
		}
		if normalizeOpenAIResponsesImageOnlyModel(decoded) {
			markDecodedModified()
			if model, ok := decoded["model"].(string); ok {
				upstreamModel = strings.TrimSpace(model)
			}
			logger.LegacyPrintf("service.openai_gateway", "[OpenAI] Normalized /responses image-only model request inbound_model=%s image_model=%s upstream_model=%s", requestView.Model, billingModel, upstreamModel)
		}
		if err := validateOpenAIResponsesImageModel(decoded, upstreamModel); err != nil {
			setOpsUpstreamError(c, http.StatusBadRequest, err.Error(), "")
			c.JSON(http.StatusBadRequest, gin.H{"error": gin.H{"type": "invalid_request_error", "message": err.Error(), "param": "model"}})
			return nil, err
		}
		if hasOpenAIImageGenerationTool(decoded) {
			imageIntent = true
			logger.LegacyPrintf("service.openai_gateway", "[OpenAI] /responses image_generation request inbound_model=%s mapped_model=%s account_type=%s", requestView.Model, upstreamModel, account.Type)
		}
		if codexImageGenerationBridgeEnabled && applyCodexImageGenerationBridgeInstructions(decoded) {
			markDecodedModified()
			logger.LegacyPrintf("service.openai_gateway", "[OpenAI] Added Codex image_generation bridge instructions")
		}
	} else if imageGenerationAllowed && imageIntent && openAIRequestBodyHasImageGenerationDeclaration(body) {
		// 完整 image_generation tool 只做 raw 计费读取，校验/桥接/旧字段迁移命中时才展开大 input map。
		logger.LegacyPrintf("service.openai_gateway", "[OpenAI] /responses image_generation request inbound_model=%s mapped_model=%s account_type=%s", requestView.Model, upstreamModel, account.Type)
	}

	if isCodexSparkModel(upstreamModel) && openAIRequestBodyMayContainImageInput(body) {
		decoded, decodeErr := ensureReqBody()
		if decodeErr != nil {
			return nil, decodeErr
		}
		if err := validateCodexSparkInput(decoded, upstreamModel); err != nil {
			setOpsUpstreamError(c, http.StatusBadRequest, err.Error(), "")
			c.JSON(http.StatusBadRequest, gin.H{"error": gin.H{"type": "invalid_request_error", "message": err.Error(), "param": "input"}})
			return nil, err
		}
	}

	// gpt-5.3-codex-spark also rejects the image_generation tool (HTTP 400,
	// param=tools). Strip it here so both APIKey and OAuth /responses paths are
	// covered regardless of the image-generation feature gate.
	if isCodexSparkModel(upstreamModel) && openAIRequestBodyHasImageGenerationDeclaration(body) {
		decoded, decodeErr := ensureReqBody()
		if decodeErr != nil {
			return nil, decodeErr
		}
		if stripCodexSparkImageGenerationTools(decoded) {
			markDecodedModified()
		}
	}

	if account.UsesOpenAICodexProtocol() {
		// Normal OAuth streams require store=false. Include the missing field
		// in the pending model/instructions edit instead of copying the entire
		// history again after decoding. Leave explicit values to the transform.
		if largeOAuthHTTP && !isCompactRequest && !compatMessagesBridge && !requestView.complexEnvelope && requestView.PromptCacheKey == "" && !requestView.toolEnvelope &&
			requestView.streamIsTrue && !requestView.HasStore && requestView.HasPatches() {
			markPatchSet("store", false)
		}
		// Keep normal history decoding and all compatibility transforms. Only
		// defer envelope edits that cannot affect model selection or headers.
		if !cacheableDefault {
			if err := prepareSegments(false); err != nil {
				return nil, err
			}
		}
		decoded, decodeErr := ensureReqBody()
		if decodeErr != nil {
			return nil, decodeErr
		}
		// Responses OAuth 与 Chat 兼容入口保持一致：纯文本 system 可以无损提升后删除，
		// JSON object 模式仍需在 input 中保留 JSON 指令供上游兼容校验。
		omitPromotedSystemMessages := !strings.EqualFold(requestView.TextFormatType, "json_object")
		codexResult := codexTransformResult{}
		if compatMessagesBridge {
			codexResult = applyCodexOAuthTransformWithOptions(decoded, codexOAuthTransformOptions{
				IsCodexCLI:                          isCodexCLI,
				IsCompact:                           isCompactRequest,
				SkipDefaultInstructions:             true,
				PreserveToolCallIDs:                 true,
				OmitPromotedSystemMessagesFromInput: omitPromotedSystemMessages,
				ResponsesLite:                       responsesLite,
			})
			ensureCodexOAuthInstructionsField(decoded)
			markDecodedModified()
		} else {
			codexResult = applyCodexOAuthTransformWithOptions(decoded, codexOAuthTransformOptions{
				IsCodexCLI:                          isCodexCLI,
				IsCompact:                           isCompactRequest,
				SkipDefaultInstructions:             realCodexLite || cacheableDefault,
				ReuseUnchangedInput:                 largeOAuthHTTP,
				PreserveUpstreamCallIDs:             isCodexCLI && deviceWireProfile,
				OmitPromotedSystemMessagesFromInput: omitPromotedSystemMessages,
				ResponsesLite:                       responsesLite,
			})
		}
		if codexResult.Error != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": gin.H{"type": "invalid_request_error", "message": codexResult.Error.Error()}})
			return nil, codexResult.Error
		}
		setCodexToolNameReverse(c, codexResult.ToolNameReverse)
		// Stage the fallback before credential scoping so the body and HTTP
		// session headers use the same seed as an explicit client cache key.
		if _, provided := decoded["prompt_cache_key"]; !provided && !compatMessagesBridge && account.IsOpenAIOAuth() {
			if key := responsesHeaderPromptCacheKey(c, apiKeyID); key != "" {
				decoded["prompt_cache_key"] = key
				markDecodedModified()
			}
		}
		if currentClientPromptCacheKey, ok := decoded["prompt_cache_key"].(string); ok {
			clientPromptCacheKey = currentClientPromptCacheKey
		}
		identityChanged := stageCodexOAuthIdentity(c, account, decoded, isCompactRequest)
		// Only this encoder owns a fresh envelope including the scoped key.
		// Metadata injection and all other identity edits still force a rewrite.
		scopedKey, _ := decoded["prompt_cache_key"].(string)
		keyOnly := cacheableDefault && segmentCandidate && requestView.PromptCacheKey != "" &&
			scopedKey != "" && scopedKey != clientPromptCacheKey && decoded["client_metadata"] == nil
		if (identityChanged && !keyOnly) || (bodyModified && !segmentCandidate) || (codexResult.Modified && !codexResult.onlyHTTPFlags) {
			markDecodedModified()
		} else if largeOAuthHTTP {
			if !segmentCandidate && !canReuseOpenAIJSONWire(body) {
				// Preserve legacy duplicate-key and invalid UTF-8 normalization.
				markDecodedModified()
			} else {
				// Keep the decoded tree current for orphan/truncation checks.
				// Materialize flags and later tier edits in one budgeted write.
				mirrorOAuthPatches = true
			}
			if mirrorOAuthPatches && codexResult.onlyHTTPFlags {
				if !requestView.StoreIsFalse {
					markPatchSet("store", false)
				}
				if !requestView.streamIsTrue {
					markPatchSet("stream", true)
				}
			}
		}
		if codexResult.NormalizedModel != "" {
			upstreamModel = codexResult.NormalizedModel
		}
		if strings.TrimSpace(clientPromptCacheKey) != "" {
			// The body now carries an account-scoped value. Keep the original here
			// so the header builder derives the same namespace exactly once.
			promptCacheKey = clientPromptCacheKey
		} else if currentPromptCacheKey, ok := decoded["prompt_cache_key"].(string); ok && currentPromptCacheKey != "" {
			// Fingerprint convergence may inject a default key when the client did
			// not provide one; preserve that existing fallback.
			promptCacheKey = currentPromptCacheKey
		} else if codexResult.PromptCacheKey != "" {
			promptCacheKey = codexResult.PromptCacheKey
		}
	}

	if !SupportsVerbosity(upstreamModel) && requestView.HasTextVerbosity {
		markPatchDelete("text.verbosity")
	}

	if !isCodexCLI {
		maxOutputTokens := requestView.MaxOutputTokens
		hasEffectiveMaxOutputTokens := maxOutputTokens.Exists() && maxOutputTokens.Type != gjson.Null
		if maxOutputTokens.Exists() {
			switch account.Platform {
			case PlatformOpenAI, PlatformDeepseek, PlatformOllamaCloud:
				// Preserve Responses-native output limits unless the selected upstream
				// explicitly rejects the field in the bounded HTTP retry loop below.
				// Ollama Cloud over-cap values are clamped after this switch.
			case PlatformAnthropic:
				decoded, decodeErr := ensureReqBody()
				if decodeErr != nil {
					return nil, decodeErr
				}
				delete(decoded, "max_output_tokens")
				if hasEffectiveMaxOutputTokens {
					if _, hasMaxTokens := decoded["max_tokens"]; !hasMaxTokens {
						decoded["max_tokens"] = maxOutputTokens.Value()
					}
				}
				markDecodedModified()
			case PlatformGemini:
				markPatchDelete("max_output_tokens")
			default:
				if !account.UsesOpenAICodexProtocol() {
					markPatchDelete("max_output_tokens")
				}
			}
		}
		// /v1/responses 的规范输出上限字段是 max_output_tokens；部分客户端仍按
		// Chat Completions 习惯发送 max_tokens，兼容 Responses 上游会拒绝该字段（#4417）。
		// 仅对 OpenAI 平台归一化：Anthropic 合法使用 max_tokens，其 max_output_tokens
		// 反向转换已在上方 switch 中处理。
		if account.Platform == PlatformOpenAI {
			if maxTokens := requestView.MaxTokens; maxTokens.Exists() {
				if !hasEffectiveMaxOutputTokens && !isCompactRequest && maxTokens.Type != gjson.Null {
					markPatchSet("max_output_tokens", maxTokens.Value())
				}
				markPatchDelete("max_tokens")
			}
		}
		if requestView.HasMaxCompletionTokens && (account.Type == AccountTypeAPIKey || account.Platform != PlatformOpenAI) {
			markPatchDelete("max_completion_tokens")
		}
		if requestView.HasPromptCacheRetention {
			markPatchDelete("prompt_cache_retention")
		}
		if requestView.HasSafetyIdentifier {
			markPatchDelete("safety_identifier")
		}
		if requestView.HasPromptCacheOptions {
			markPatchDelete("prompt_cache_options")
		}
	}
	// Ollama Cloud（实际 Responses 上游为 ollama.com）输出上限 clamp：对 Codex 与
	// 非 Codex 客户端一律执行（真实 Codex 客户端同样会带超限 max_output_tokens 被
	// ollama.com 以 400 拒绝）。在 `!isCodexCLI` 归一化块之后独立调用：非 Codex 时
	// 位于平台字段归一化之后，不跳过原有平台 switch（patch 按追加顺序应用，set 在
	// 先前的 delete/set 之后生效）；Codex 请求不做归一化，直接按 body 现值判定。
	// 生效值来自 max_tokens（无 max_output_tokens 的非 openai 平台）时，
	// markPatchDelete("max_tokens") 与第 601 行一样按追加顺序在 set 之后应用。
	if clampedCap, ok, sourceField := ollamaCloudResponsesMaxOutputTokensClamp(account, upstreamModel, body); ok {
		markPatchSet("max_output_tokens", clampedCap)
		if sourceField == "max_tokens" {
			markPatchDelete("max_tokens")
		}
	}
	if wsDecision.Transport != OpenAIUpstreamTransportResponsesWebsocketV2 &&
		!account.IsOpenAIApiKey() && requestView.HasPreviousResponseID {
		markPatchDelete("previous_response_id")
	}
	if openAIRequestBodyMayContainEmptyImage(body, fields) {
		decoded, decodeErr := ensureReqBody()
		if decodeErr != nil {
			return nil, decodeErr
		}
		if sanitizeEmptyBase64InputImagesInOpenAIRequestBodyMap(decoded) {
			markDecodedModified()
		}
	}

	rawTier := requestView.ServiceTier
	if forcedTier := openAIGroupForcedServiceTier(ctx, account, upstreamModel); forcedTier != "" {
		rawTier = forcedTier
		if requestView.ServiceTier != forcedTier {
			markPatchSet("service_tier", forcedTier)
		}
	}
	if rawTier != "" {
		if normTier := normalizedOpenAIServiceTierValue(rawTier); normTier != "" {
			action, errMsg := s.evaluateOpenAIFastPolicy(ctx, account, upstreamModel, normTier)
			switch action {
			case BetaPolicyActionBlock:
				msg := errMsg
				if msg == "" {
					msg = fmt.Sprintf("openai service_tier=%s is not allowed for model %s", normTier, upstreamModel)
				}
				blocked := &OpenAIFastBlockedError{Message: msg}
				writeOpenAIFastPolicyBlockedResponse(c, blocked)
				return nil, blocked
			case BetaPolicyActionFilter:
				markPatchDelete("service_tier")
			case OpenAIFastPolicyActionForcePriority:
				if rawTier != OpenAIFastTierPriority {
					markPatchSet("service_tier", OpenAIFastTierPriority)
				}
			default:
				if normTier != rawTier {
					markPatchSet("service_tier", normTier)
				}
			}
		}
	} else if s.shouldForceOpenAIFastPriorityForMissingTier(ctx, account, upstreamModel) {
		markPatchSet("service_tier", OpenAIFastTierPriority)
	}

	if account.UsesOpenAICodexProtocol() {
		decoded, decodeErr := ensureReqBody()
		if decodeErr != nil {
			return nil, decodeErr
		}
		if input, ok := decoded["input"].([]any); ok && sanitizeOpenAIResponsesOrphanToolOutputs(
			decoded,
			input,
			strings.TrimSpace(firstNonEmptyString(decoded["previous_response_id"])) != "",
		) {
			markDecodedModified()
		}
	}
	if reqBody != nil || openAIResponsesInputMayNeedTruncation(body) {
		decoded, decodeErr := ensureReqBody()
		if decodeErr != nil {
			return nil, decodeErr
		}
		if truncateOpenAIResponsesInputText(decoded) {
			markDecodedModified()
		}
	}

	var segments *segmentedOpenAIBody
	var segmentCtx context.Context
	if segmentCandidate && bodyModified && requestView.canSegmentEdits(cacheableDefault) {
		start := time.Now()
		patchCtx, release := httputil.WithRequestBodyMemoryScope(ctx)
		var buildErr error
		if cacheableDefault {
			segments, buildErr = requestView.segmentCacheableBodyWithBudget(patchCtx, reqBody)
		} else {
			segments = requestView.segmentBody()
		}
		segmentStats.elapsed += time.Since(start)
		if segments != nil {
			// Dense wire values are already charged. Keep the original floor
			// and space for the contiguous replay while those values are live.
			replay := max(len(body)-segments.denseCapacity, int(segments.size()))
			buildErr = httputil.ReserveRequestBodyMemory(patchCtx, int64(replay))
		}
		if buildErr != nil {
			release()
			segmentStats.result, segmentStats.reason = codexFailure, "budget"
			return nil, buildErr
		}
		if segments == nil {
			release()
			segmentStats.reason = "materialize"
		} else {
			segmentCtx = patchCtx
			releasePatchedBodyMemory()
			releasePatchedBodyMemory = release
			bodyModified = false
			reqBody = nil
		}
	}
	if bodyModified {
		if segmentCandidate && cacheableDefault {
			// A scalar patch writer cannot express the developer insertion.
			// Late edits are already mirrored in the attempt's decoded tree.
			markDecodedModified()
		}
		if err := flushPatches(); err != nil {
			return nil, err
		}
		if bodyModified {
			decoded, decodeErr := ensureReqBody()
			if decodeErr != nil {
				return nil, decodeErr
			}
			var marshalErr error
			if segmentAttempted {
				patchCtx, release := httputil.WithRequestBodyMemoryScope(ctx)
				// The fallback owns the last reference to late-expanded history.
				reqBody = nil
				body, marshalErr = marshalSegmentFallback(patchCtx, decoded, len(body))
				if marshalErr != nil {
					release()
					if errors.Is(marshalErr, httputil.ErrRequestBodyMemoryBudget) {
						segmentStats.result, segmentStats.reason = codexFailure, "budget"
					}
				} else {
					releasePatchedBodyMemory()
					releasePatchedBodyMemory = release
				}
			} else {
				body, marshalErr = marshalOpenAIRequestBody(decoded, len(body))
			}
			if marshalErr != nil {
				return nil, fmt.Errorf("serialize request body: %w", marshalErr)
			}
			requestView = newOpenAIRequestView(body)
		}
	}
	if segmentAttempted {
		// HTTP retries decode the final wire on demand. The history and the
		// output coexist through serialization, but not through the upload.
		reqBody, historyCtx = nil, nil
		releaseHistory()
	}
	flattenSegments := func() {
		denseCapacity := segments.denseCapacity
		body = segments.bytes()
		segments = nil
		httputil.ReleaseRequestBodyMemory(segmentCtx, int64(denseCapacity))
		requestView = newOpenAIRequestView(body)
	}
	for {
		final, changed, err := finalizeOpenAIResponsesHistory(ctx, account, upstreamModel, body, isCompactRequest, responsesLite, bodyValidated)
		if err != nil {
			if IsReasoningEffortPolicyDenied(err) {
				writeOpenAIReasoningEffortPolicyDeniedResponse(c, err)
			}
			return nil, err
		}
		if !changed {
			break
		}
		if segments != nil {
			// A late policy edit invalidates the borrowed offsets. Re-run once
			// with the complete patched envelope, never send the stale segments.
			flattenSegments()
			continue
		}
		body, reqBody = final, nil
		requestView = newOpenAIRequestView(body)
		break
	}
	// 剥离本会话或同 API Key 在目标账号上已被上游判定失效的加密项（invalid_encrypted_content lineage），
	// 阻断同一失效密文随客户端历史在每一轮重复触发"被拒→剥离→重试/重连"。
	// 会话键优先沿用客户端原始身份派生的执行作用域（与 WS 接入路径一致），
	// 避免账号 namespace/指纹改写或重试体改写导致键漂移。
	lineageGroupID := getOpenAIGroupIDFromContext(c)
	lineageSessionHash := ""
	resolveLineageSessionHash := func() string {
		if lineageSessionHash != "" {
			return lineageSessionHash
		}
		if wsExecutionScope != "" {
			lineageSessionHash = wsExecutionScope
			return lineageSessionHash
		}
		if scope, _ := resolveOpenAIWSExecutionScope(c, canonicalImageIntentBody, apiKeyID); scope != "" {
			lineageSessionHash = scope
			return lineageSessionHash
		}
		lineageSessionHash = s.GenerateSessionHash(c, canonicalImageIntentBody)
		return lineageSessionHash
	}
	// Both segment allowlists exclude encrypted history.
	if stateStore := s.getOpenAIWSStateStore(); segments == nil && stateStore != nil && stateStore.HasAnySessionInvalidEncryptedContent() {
		if invalidDigests := s.invalidEncryptedContentDigestsForAccount(lineageGroupID, resolveLineageSessionHash(), apiKeyID, account.ID); len(invalidDigests) > 0 {
			strippedBody, strippedCount := s.stripSessionInvalidEncryptedContentLogged(
				body, invalidDigests, "invalid_encrypted_lineage_strip", account.ID, 0,
			)
			if strippedCount > 0 {
				body = strippedBody
				requestView = newOpenAIRequestView(body)
				reqBody = nil
			}
		}
	}
	imageBillingModel := ""
	imageSizeTier := ""
	imageInputSize := ""
	if imageIntent {
		var imageCfg OpenAIResponsesImageBillingConfig
		var imageCfgErr error
		if reqBody != nil {
			imageCfg, imageCfgErr = resolveOpenAIResponsesImageBillingConfigDetailed(reqBody, billingModel)
		} else {
			imageCfg, imageCfgErr = resolveOpenAIResponsesImageBillingConfigDetailedFromBody(body, billingModel)
		}
		if imageCfgErr != nil {
			setOpsUpstreamError(c, http.StatusBadRequest, imageCfgErr.Error(), "")
			c.JSON(http.StatusBadRequest, gin.H{"error": gin.H{"type": "invalid_request_error", "message": imageCfgErr.Error(), "param": "size"}})
			return nil, imageCfgErr
		}
		imageBillingModel = imageCfg.Model
		imageSizeTier = imageCfg.SizeTier
		imageInputSize = imageCfg.InputSize
	}
	// HTTP retries can decode the finalized bytes on demand. Most streams never
	// retry, so avoid retaining the full object tree while waiting for tokens.
	if len(body) >= largeOpenAIRequestBytes && wsDecision.Transport != OpenAIUpstreamTransportResponsesWebsocketV2 && !requestView.HasPatches() {
		reqBody = nil
	}
	// Get access token
	token, _, err := s.GetAccessToken(ctx, account)
	if err != nil {
		return nil, err
	}
	SetOpsUpstreamModel(c, upstreamModel)

	// 命中 WS 时仅走 WebSocket Mode；不再自动回退 HTTP。
	if wsDecision.Transport == OpenAIUpstreamTransportResponsesWebsocketV2 {
		// WS 分支需要结构化 payload 与重连恢复，命中后再触发 full-map decode。
		wsReqBody, err := ensureReqBody()
		if err != nil {
			return nil, err
		}
		_, hasPreviousResponseID := wsReqBody["previous_response_id"]
		logOpenAIWSModeDebug(
			"forward_start account_id=%d account_type=%s model=%s stream=%v has_previous_response_id=%v",
			account.ID,
			account.Type,
			upstreamModel,
			reqStream,
			hasPreviousResponseID,
		)
		maxAttempts := openAIWSReconnectRetryLimit + 1
		wsAttempts := 0
		var wsResult *OpenAIForwardResult
		var wsErr error
		wsLastFailureReason := ""
		agentTaskRecoveryTried := false
		wsPrevResponseRecoveryTried := false
		wsInvalidEncryptedTargetedRetried := false
		wsInvalidEncryptedFullRetried := false
		wsLineageAttemptBody := body
		recoverPrevResponseNotFound := func(attempt int) bool {
			if wsPrevResponseRecoveryTried {
				return false
			}
			previousResponseID := openAIWSPayloadString(wsReqBody, "previous_response_id")
			if previousResponseID == "" {
				logOpenAIWSModeInfo(
					"reconnect_prev_response_recovery_skip account_id=%d attempt=%d reason=missing_previous_response_id previous_response_id_present=false",
					account.ID,
					attempt,
				)
				return false
			}
			if HasFunctionCallOutput(wsReqBody) {
				logOpenAIWSModeInfo(
					"reconnect_prev_response_recovery_skip account_id=%d attempt=%d reason=has_function_call_output previous_response_id_present=true",
					account.ID,
					attempt,
				)
				return false
			}
			delete(wsReqBody, "previous_response_id")
			wsPrevResponseRecoveryTried = true
			logOpenAIWSModeInfo(
				"reconnect_prev_response_recovery account_id=%d attempt=%d action=drop_previous_response_id retry=1 previous_response_id=%s previous_response_id_kind=%s",
				account.ID,
				attempt,
				truncateOpenAIWSLogValue(previousResponseID, openAIWSIDValueMaxLen),
				normalizeOpenAIWSLogValue(ClassifyOpenAIPreviousResponseIDKind(previousResponseID)),
			)
			return true
		}
		recoverInvalidEncryptedContent := func(attempt int, errMessage string) bool {
			// 无论是否继续重试，先把本次被拒的密文摘要记入 lineage；摘要取自本次尝试
			// 实际发送的载荷，避免前一次精准剥离后重复收集旧项。
			invalidDigests, targeted := collectOpenAIEncryptedContentDigestsForErrorRaw(wsLineageAttemptBody, errMessage)
			if len(invalidDigests) > 0 {
				s.markOpenAIWSInvalidEncryptedContentLineageForAccount(lineageGroupID, resolveLineageSessionHash(), apiKeyID, account.ID, invalidDigests, targeted)
			}
			if wsInvalidEncryptedFullRetried {
				return false
			}
			removedReasoningItems := false
			usedTargetedStrip := false
			if targeted && !wsInvalidEncryptedTargetedRetried {
				if digestSet := openAIEncryptedDigestSet(invalidDigests); len(digestSet) > 0 &&
					stripOpenAIInvalidEncryptedContentItems(wsReqBody, digestSet) > 0 {
					removedReasoningItems = true
					usedTargetedStrip = true
				}
			}
			if !removedReasoningItems {
				removedReasoningItems = trimOpenAIEncryptedReasoningItems(wsReqBody)
			}
			if !removedReasoningItems {
				logOpenAIWSModeInfo(
					"reconnect_invalid_encrypted_content_recovery_skip account_id=%d attempt=%d reason=missing_encrypted_reasoning_items",
					account.ID,
					attempt,
				)
				return false
			}
			if usedTargetedStrip {
				wsInvalidEncryptedTargetedRetried = true
				if updatedBody, marshalErr := marshalOpenAIUpstreamJSON(wsReqBody); marshalErr == nil {
					wsLineageAttemptBody = updatedBody
				}
			} else {
				wsInvalidEncryptedFullRetried = true
			}
			previousResponseID := openAIWSPayloadString(wsReqBody, "previous_response_id")
			hasFunctionCallOutput := HasFunctionCallOutput(wsReqBody)
			if previousResponseID != "" && !hasFunctionCallOutput {
				delete(wsReqBody, "previous_response_id")
			}
			logOpenAIWSModeInfo(
				"reconnect_invalid_encrypted_content_recovery account_id=%d attempt=%d action=drop_encrypted_reasoning_items retry=1 targeted=%v previous_response_id_present=%v previous_response_id=%s previous_response_id_kind=%s has_function_call_output=%v dropped_previous_response_id=%v",
				account.ID,
				attempt,
				usedTargetedStrip,
				previousResponseID != "",
				truncateOpenAIWSLogValue(previousResponseID, openAIWSIDValueMaxLen),
				normalizeOpenAIWSLogValue(ClassifyOpenAIPreviousResponseIDKind(previousResponseID)),
				hasFunctionCallOutput,
				previousResponseID != "" && !hasFunctionCallOutput,
			)
			return true
		}
		retryBudget := s.openAIWSRetryTotalBudget()
		retryStartedAt := time.Now()
	wsRetryLoop:
		for attempt := 1; attempt <= maxAttempts; attempt++ {
			wsAttempts = attempt
			wsAttemptStart := beginGatewayUpstreamAttempt(c)
			wsResult, wsErr = s.forwardOpenAIWSV2(
				ctx,
				c,
				account,
				wsReqBody,
				clientPromptCacheKey,
				wsExecutionScope,
				token,
				wsDecision,
				isCodexCLI,
				reqStream,
				originalModel,
				upstreamModel,
				startTime,
				attempt,
				wsLastFailureReason,
				&agentTaskRecoveryTried,
			)
			finishGatewayWebSocketAttempt(c, wsAttemptStart, wsErr)
			if wsErr == nil || wsResult.HasFailedDeliveryReceipt() {
				break
			}
			if c != nil && c.Writer != nil && c.Writer.Written() {
				break
			}
			var taskRecoveredErr *agentIdentityTaskRecoveredError
			if errors.As(wsErr, &taskRecoveredErr) {
				continue
			}

			reason, retryable := classifyOpenAIWSReconnectReason(wsErr)
			if reason != "" {
				wsLastFailureReason = reason
			}
			// previous_response_not_found 说明续链锚点不可用：
			// 对非 function_call_output 场景，允许一次“去掉 previous_response_id 后重放”。
			if reason == "previous_response_not_found" && recoverPrevResponseNotFound(attempt) {
				continue
			}
			if reason == "invalid_encrypted_content" && recoverInvalidEncryptedContent(attempt, wsErr.Error()) {
				continue
			}
			if retryable && attempt < maxAttempts {
				backoff := s.openAIWSRetryBackoff(attempt)
				if retryBudget > 0 && time.Since(retryStartedAt)+backoff > retryBudget {
					s.recordOpenAIWSRetryExhausted()
					logOpenAIWSModeInfo(
						"reconnect_budget_exhausted account_id=%d attempts=%d max_retries=%d reason=%s elapsed_ms=%d budget_ms=%d",
						account.ID,
						attempt,
						openAIWSReconnectRetryLimit,
						normalizeOpenAIWSLogValue(reason),
						time.Since(retryStartedAt).Milliseconds(),
						retryBudget.Milliseconds(),
					)
					break
				}
				s.recordOpenAIWSRetryAttempt(backoff)
				logOpenAIWSModeInfo(
					"reconnect_retry account_id=%d retry=%d max_retries=%d reason=%s backoff_ms=%d",
					account.ID,
					attempt,
					openAIWSReconnectRetryLimit,
					normalizeOpenAIWSLogValue(reason),
					backoff.Milliseconds(),
				)
				if backoff > 0 {
					timer := time.NewTimer(backoff)
					select {
					case <-ctx.Done():
						if !timer.Stop() {
							<-timer.C
						}
						wsErr = wrapOpenAIWSFallback("retry_backoff_canceled", ctx.Err())
						break wsRetryLoop
					case <-timer.C:
					}
				}
				continue
			}
			if retryable {
				s.recordOpenAIWSRetryExhausted()
				logOpenAIWSModeInfo(
					"reconnect_exhausted account_id=%d attempts=%d max_retries=%d reason=%s",
					account.ID,
					attempt,
					openAIWSReconnectRetryLimit,
					normalizeOpenAIWSLogValue(reason),
				)
			} else if reason != "" {
				s.recordOpenAIWSNonRetryableFastFallback()
				logOpenAIWSModeInfo(
					"reconnect_stop account_id=%d attempt=%d reason=%s",
					account.ID,
					attempt,
					normalizeOpenAIWSLogValue(reason),
				)
			}
			break
		}
		if wsErr != nil && wsResult.HasFailedDeliveryReceipt() {
			wsResult.UpstreamModel = upstreamModel
			wsResult.BillingModel = billingModel
			return wsResult, wsErr
		}
		if wsErr == nil {
			firstTokenMs := int64(0)
			hasFirstTokenMs := wsResult != nil && wsResult.FirstTokenMs != nil
			if hasFirstTokenMs {
				firstTokenMs = int64(*wsResult.FirstTokenMs)
			}
			requestID := ""
			if wsResult != nil {
				requestID = strings.TrimSpace(wsResult.RequestID)
			}
			logOpenAIWSModeDebug(
				"forward_succeeded account_id=%d request_id=%s stream=%v has_first_token_ms=%v first_token_ms=%d ws_attempts=%d",
				account.ID,
				requestID,
				reqStream,
				hasFirstTokenMs,
				firstTokenMs,
				wsAttempts,
			)
			wsResult.UpstreamModel = upstreamModel
			if wsResult.BillingModel == "" {
				wsResult.BillingModel = billingModel
			}
			if wsResult.ImageCount > 0 {
				wsResult.ImageSize = imageSizeTier
				wsResult.ImageInputSize = imageInputSize
				wsResult.BillingModel = imageBillingModel
			}
			return wsResult, nil
		}
		s.writeOpenAIWSFallbackErrorResponse(c, account, wsErr)
		return nil, wsErr
	}

	reasoningEffort := extractOpenAIReasoningEffortFromView(requestView, upstreamModel, billingModel, originalModel)
	// 国产模型默认 effort 补充：此处 reqModel 已被 mapping 重写为 billingModel。
	reasoningEffort = ApplyThinkingEnabledFallback(reasoningEffort, body, reqModel)
	reasoningEffortValue := ""
	if reasoningEffort != nil {
		reasoningEffortValue = *reasoningEffort
	}
	firstOutputTimeout := time.Duration(0)
	if reqStream && account.Platform == PlatformOpenAI {
		firstOutputTimeout = s.openAIFirstOutputTimeout(reasoningEffortValue)
	}

	// An alternate gateway gets exactly one HTTP attempt, including internal retries.
	filteredRetry, filteredEnabled := ctx.Value(requestFilteredKey{}).(bool)
	var filteredHost string
	if filteredEnabled {
		filteredHost = s.OpenAIRequestFilteredHost(account)
	}
	httpInvalidEncryptedTargetedRetried := filteredRetry
	httpInvalidEncryptedFullRetried := filteredRetry
	grokCompactionReplayRetryTried := filteredRetry
	accountBoundHistoryRetryTried := filteredRetry
	compactModelFallbackRetried := filteredRetry
	agentTaskRecoveryTried := filteredRetry
	// #8933: the whole request gets at most one extra attempt after an upstream
	// connection reset that happened before any byte reached the client. The
	// retry stays on the same account and is invisible to failover accounting.
	connectionResetRetryUsed := filteredRetry
	var retryFrame *codexRetryFrame
	if !filteredRetry && reqStream && account.UsesOpenAICodexProtocol() && len(body) >= largeOpenAIRequestBytes && extensionEnabled(extSmartResources) {
		retryFrame = new(codexRetryFrame)
		defer retryFrame.clear()
	}
	rejectedFieldRetryState := openAIResponsesRejectedFieldRetryStateForRequest(c, body)
	materializeSegments := func() {
		flattenSegments()
		rejectedFieldRetryState = openAIResponsesRejectedFieldRetryStateForRequest(c, body)
	}
	// A successful HTTP status can still carry a retryable SSE failure. Release
	// the previous stream and its header guard before starting another attempt.
	var responseBody io.ReadCloser
	closeResponseBody := func() {
		if responseBody != nil {
			_ = responseBody.Close()
			responseBody = nil
		}
	}
	defer closeResponseBody()
	for {
		closeResponseBody()
		ResetOpsUpstreamAttemptObservation(c)
		// Build upstream request
		upstreamCtx, releaseUpstreamCtx := detachUpstreamContext(ctx)
		if retryFrame != nil && (!connectionResetRetryUsed || retryFrame.armed) {
			upstreamCtx = context.WithValue(upstreamCtx, codexFrameKey{}, retryFrame)
		}
		var headerGuard *openAIFirstOutputHeaderGuard
		if firstOutputTimeout > 0 {
			upstreamCtx, headerGuard = newOpenAIFirstOutputHeaderGuard(
				upstreamCtx, releaseUpstreamCtx, startTime.Add(firstOutputTimeout),
			)
		}
		syncOpenAIResponsesInstructionsEchoRaw(c, requestView.HasInstructions, requestView.InstructionsRaw)
		upstreamReq, err := s.buildUpstreamRequestWithSegments(upstreamCtx, c, account, body, token, reqStream, promptCacheKey, isCodexCLI, segments)
		if segments != nil && errors.Is(err, errSegmentWireChanged) {
			segmentStats.reason = "wire_changed"
			materializeSegments()
			upstreamReq, err = s.buildUpstreamRequest(upstreamCtx, c, account, body, token, reqStream, promptCacheKey, isCodexCLI)
		}
		if headerGuard == nil {
			releaseUpstreamCtx()
		}
		if err != nil {
			if headerGuard != nil {
				headerGuard.close()
			}
			return nil, err
		}

		// The native API-key path sends body unchanged after per-account
		// normalization. Never replay tools, including implicit image bridges.
		unsafeReplay := filteredRetry && (filteredHost == "" || imageIntent || !OpenAIRequestFilteredReplaySafe(c, body))
		wrongDestination := filteredHost != "" && (upstreamReq.URL.Scheme != "https" ||
			!strings.EqualFold(strings.TrimSuffix(upstreamReq.URL.Hostname(), "."), filteredHost))
		if unsafeReplay || wrongDestination {
			if headerGuard != nil {
				headerGuard.close()
			}
			_ = upstreamReq.Body.Close()
			failure := requestFilteredFailure()
			failure.NextAccountAction = NextAccountStop
			return nil, failure
		}
		if filteredHost != "" {
			upstreamReq = upstreamReq.WithContext(WithHTTPUpstreamRedirectsDisabled(upstreamReq.Context()))
			if filteredRetry {
				// Recovered-error events auto-enrich with client identifiers.
				// Emit only fixed fields through the Ops system log instead.
				logger.WriteSinkEvent("info", requestFilteredAuditComponent, "alternate_attempt", nil)
			}
		}

		// Get proxy URL
		proxyURL := ""
		if account.ProxyID != nil && account.Proxy != nil {
			proxyURL = account.Proxy.URL()
		}

		// Send request
		// Capture local preparation (including token acquisition and request
		// serialization) separately from the upstream header wait.
		if c != nil {
			if !opsContextValuePresent(c, OpsPreUpstreamLatencyMsKey) {
				SetOpsLatencyMs(c, OpsPreUpstreamLatencyMsKey, time.Since(startTime).Milliseconds())
			}
		}
		// Snapshot the client-visible byte count before the attempt so the reset
		// retry below can prove this attempt wrote nothing (keepalive comments are
		// excluded, matching the first-output failover accounting).
		attemptOutputSizeBefore := OpenAICompactKeepaliveAdjustedWrittenSize(c)
		resp, err := s.doOpenAIUpstream(upstreamReq, proxyURL, account, c)
		segmentStats.finish(segments)
		if headerGuard != nil && headerGuard.stopHeaderWait() {
			if resp != nil && resp.Body != nil {
				_ = resp.Body.Close()
			}
			headerGuard.close()
			return nil, s.newOpenAIFirstOutputTimeoutError(
				ctx, c, account, opsUpstreamProxyID(account), opsUpstreamProxyName(account),
				startTime, originalModel, reasoningEffortValue,
				firstOutputTimeout, "response_headers", nil,
			)
		}
		if err != nil {
			if resp != nil && resp.Body != nil {
				_ = resp.Body.Close()
			}
			if headerGuard != nil {
				headerGuard.close()
			}
			// #8933: a reset/EOF on the established upstream connection failed this
			// request before the first client byte. The same account is still healthy
			// (the shared connection died), so replay once on a fresh connection
			// instead of turning the incident into an account failure / 502.
			if !connectionResetRetryUsed && !openAIUpstreamRequestMayHaveReachedUpstreamViaPlugin(err) && openAIUpstreamResetRetryAllowed(
				c, upstreamReq, ctx, attemptOutputSizeBefore, isOpenAIUpstreamConnectionResetError(err),
			) {
				connectionResetRetryUsed = true
				retryFrame.allowReset()
				logger.LegacyPrintf("service.openai_gateway", "[OpenAI] Retrying once on the same account after upstream connection reset before any client output (account: %s): %v", account.Name, err)
				continue
			}
			// Transport-level failure (proxy/DNS/TCP/TLS — no HTTP response). Convert to
			// a failover so the handler switches to a healthy account, and temporarily
			// unschedule the account on durable faults (e.g. rejected proxy credentials).
			return nil, s.handleOpenAIUpstreamTransportError(ctx, c, account, err, false)
		}
		if headerGuard != nil {
			resp.Body = &openAIRequestContextReadCloser{ReadCloser: resp.Body, cleanup: headerGuard.close}
		}

		if filteredHost != "" && resp.StatusCode >= 300 && resp.StatusCode < 400 {
			_ = resp.Body.Close()
			if filteredRetry {
				return nil, requestFilteredFailure()
			}
			return nil, &UpstreamFailoverError{StatusCode: http.StatusBadGateway,
				Stage: GatewayFailureStageRequestCompatibility, Scope: GatewayFailureScopeRequest, NextAccountAction: NextAccountStop}
		}

		// Handle error response
		if resp.StatusCode >= 400 {
			retryFrame.clear()
			if segments != nil {
				materializeSegments()
			}
			respBody, readErr := s.readUpstreamErrorBodyWithError(resp)
			_ = resp.Body.Close()
			resp.Body = io.NopCloser(bytes.NewReader(respBody))

			upstreamMsg := strings.TrimSpace(extractUpstreamErrorMessage(respBody))
			upstreamMsg = sanitizeUpstreamErrorMessage(upstreamMsg)
			upstreamCode := extractUpstreamErrorCode(respBody)
			if !agentTaskRecoveryTried && s.isAgentIdentityAccount(ctx, account) && isAgentIdentityTaskInvalidHTTPResponse(resp.StatusCode, respBody) {
				agentTaskRecoveryTried = true
				expectedTaskID := account.GetCredential("task_id")
				if err := s.recoverAgentIdentityTask(ctx, account, expectedTaskID); err != nil {
					return nil, fmt.Errorf("agent identity task recovery failed: %w", err)
				}
				continue
			}
			respBody = s.redactAgentIdentitySensitiveBody(ctx, account, respBody)
			resp.Body = io.NopCloser(bytes.NewReader(respBody))
			if filteredHost != "" && resp.StatusCode == http.StatusBadRequest && s.requestFilteredSignal(c, respBody) {
				failure := requestFilteredFailure()
				if readErr != nil || imageIntent || !OpenAIRequestFilteredReplaySafe(c, body) {
					failure.NextAccountAction = NextAccountStop
				}
				logger.WriteSinkEvent("info", requestFilteredAuditComponent, "rejected", nil)
				return nil, failure
			}
			if !grokCompactionReplayRetryTried &&
				isOpenCodeGoGrokResponsesRoute(account, upstreamModel) &&
				isGrokCompactionReplayDecodeError(resp.StatusCode, respBody) {
				retryBody, changed, retryErr := sanitizeGrokCompactionReplayBody(body)
				if retryErr != nil {
					return nil, fmt.Errorf("prepare OpenCode Go Grok compaction replay retry: %w", retryErr)
				}
				if changed {
					body = retryBody
					requestView = newOpenAIRequestView(body)
					reqBody = nil
					grokCompactionReplayRetryTried = true
					rejectedFieldRetryState.remember(body)
					logger.LegacyPrintf(
						"service.openai_gateway",
						"[OpenCode Go Grok] Retrying Responses request after compaction decode failure (account: %s)",
						account.Name,
					)
					continue
				}
			}
			invalidEncryptedContentError := upstreamCode == "invalid_encrypted_content" ||
				(upstreamCode == "thinking_signature_invalid" &&
					strings.Contains(upstreamMsg, "The encrypted content") &&
					strings.Contains(upstreamMsg, "could not be verified") &&
					strings.Contains(upstreamMsg, "could not be decrypted or parsed"))
			if resp.StatusCode == http.StatusBadRequest && invalidEncryptedContentError {
				// body is the current attempt's wire after segment materialization.
				invalidDigests, targeted := collectOpenAIEncryptedContentDigestsForErrorRaw(body, upstreamMsg)
				if len(invalidDigests) > 0 {
					s.markOpenAIWSInvalidEncryptedContentLineageForAccount(lineageGroupID, resolveLineageSessionHash(), apiKeyID, account.ID, invalidDigests, targeted)
				}
				if !httpInvalidEncryptedFullRetried {
					decoded, decodeErr := ensureReqBody()
					if decodeErr != nil {
						return nil, decodeErr
					}
					removed := false
					usedTargetedStrip := false
					if targeted && !httpInvalidEncryptedTargetedRetried {
						if digestSet := openAIEncryptedDigestSet(invalidDigests); len(digestSet) > 0 &&
							stripOpenAIInvalidEncryptedContentItems(decoded, digestSet) > 0 {
							removed = true
							usedTargetedStrip = true
						}
					}
					if !removed {
						removed = trimOpenAIEncryptedReasoningItems(decoded)
					}
					if removed {
						body, err = marshalOpenAIRequestBody(decoded, len(body))
						if err != nil {
							return nil, fmt.Errorf("serialize invalid_encrypted_content retry body: %w", err)
						}
						requestView = newOpenAIRequestView(body)
						if usedTargetedStrip {
							httpInvalidEncryptedTargetedRetried = true
						} else {
							httpInvalidEncryptedFullRetried = true
						}
						rejectedFieldRetryState.remember(body)
						logger.LegacyPrintf("service.openai_gateway", "[OpenAI] Retrying non-WSv2 request after invalid_encrypted_content (account: %s, targeted: %v)", account.Name, usedTargetedStrip)
						continue
					}
					logger.LegacyPrintf("service.openai_gateway", "[OpenAI] Skip non-WSv2 invalid_encrypted_content retry because encrypted reasoning items are missing (account: %s)", account.Name)
				}
			}
			if !accountBoundHistoryRetryTried && isOpenAIAccountBoundHistoryError(resp.StatusCode, respBody) {
				accountBoundHistoryRetryTried = true
				retryBody, retry, retryErr := buildOpenAISelfContainedRetryBody(body)
				if retryErr != nil {
					return nil, retryErr
				}
				if retry {
					body = retryBody
					requestView = newOpenAIRequestView(body)
					reqBody = nil
					rejectedFieldRetryState.remember(body)
					logger.LegacyPrintf("service.openai_gateway", "[OpenAI] Retrying non-WSv2 request once without account-bound history (account: %s)", account.Name)
					continue
				}
				logger.LegacyPrintf("service.openai_gateway", "[OpenAI] Skip account-bound history retry because the request is not self-contained without it (account: %s)", account.Name)
			}
			if retryBody, reason, changed, retryErr := normalizeOpenAIResponsesRejectedFieldRetryBody(resp.StatusCode, body, respBody); retryErr != nil {
				return nil, fmt.Errorf("normalize rejected Responses field retry body: %w", retryErr)
			} else if changed && !filteredRetry && rejectedFieldRetryState.Allow(retryBody) {
				body = retryBody
				requestView = newOpenAIRequestView(body)
				reqBody = nil
				logger.LegacyPrintf("service.openai_gateway", "[OpenAI] Retrying non-WSv2 request after %s (account: %s)", reason, account.Name)
				continue
			}
			if retryBody, fallbackModel, retry := s.prepareOpenAICompactFallbackRetry(
				c, account, requestedModel, body, resp.StatusCode, upstreamMsg, respBody, compactModelFallbackRetried,
			); retry {
				if retryBody, err = withCompactFallbackInstructions(retryBody, liteFallbackInstructions); err != nil {
					return nil, fmt.Errorf("set compact fallback instructions: %w", err)
				}
				s.appendOpenAICompactFallbackRetryOps(c, account, resp, respBody, upstreamMsg, false)
				fromModel := requestView.Model
				body = retryBody
				requestView = newOpenAIRequestView(body)
				reqBody = nil
				upstreamModel = fallbackModel
				compactModelFallbackRetried = true
				SetOpsUpstreamModel(c, fallbackModel)
				logger.LegacyPrintf(
					"service.openai_gateway",
					"[OpenAI] Retrying explicit compact request once with fallback model (account: %s, from: %s, to: %s, upstream_code: %s)",
					account.Name, fromModel, fallbackModel, upstreamCode,
				)
				continue
			}
			if !isClaudeSafeguardForAccount(account, resp.StatusCode, respBody, originalModel, billingModel, upstreamModel) &&
				s.shouldFailoverOpenAIUpstreamResponse(account, resp.StatusCode, upstreamMsg, respBody) {
				upstreamDetail := ""
				if s.cfg != nil && s.cfg.Gateway.LogUpstreamErrorBody {
					maxBytes := s.cfg.Gateway.LogUpstreamErrorBodyMaxBytes
					if maxBytes <= 0 {
						maxBytes = 2048
					}
					upstreamDetail = truncateString(string(respBody), maxBytes)
				}
				appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
					ProxyID:            opsUpstreamProxyID(account),
					ProxyName:          opsUpstreamProxyName(account),
					Platform:           account.Platform,
					AccountID:          account.ID,
					AccountName:        account.Name,
					UpstreamStatusCode: resp.StatusCode,
					UpstreamRequestID:  resp.Header.Get("x-request-id"),
					Kind:               "failover",
					Message:            upstreamMsg,
					Detail:             upstreamDetail,
				})

				shouldDisable := s.handleFailoverSideEffects(ctx, resp, account, respBody, upstreamModel)
				return nil, s.newOpenAIAccountFailoverError(
					account,
					resp.StatusCode,
					resp.Header,
					respBody,
					upstreamMsg,
					shouldDisable,
					!shouldDisable && account.IsPoolMode() && (account.IsPoolModeRetryableStatus(resp.StatusCode) || isOpenAITransientProcessingError(resp.StatusCode, upstreamMsg, respBody)),
				)
			}
			return s.handleErrorResponse(ctx, resp, c, account, body, resolveOpenAIErrorSchedulingModel(billingModel, upstreamModel))
		}
		if mapping, ok := openAIResponsesClientToolMapping(c); ok && isEventStreamResponse(resp.Header) {
			maxLineSize := defaultMaxLineSize
			if s.cfg != nil && s.cfg.Gateway.MaxLineSize > 0 {
				maxLineSize = s.cfg.Gateway.MaxLineSize
			}
			resp.Body = newResponsesClientToolStreamBody(resp.Body, mapping, maxLineSize, s.cfg)
		}
		responseBody = resp.Body

		serviceTier := normalizeOpenAIServiceTier(requestView.ServiceTier)
		// 上游接受后只保留计费需要的标量，避免响应处理期间继续保活完整 input/tools map。
		reqBody = nil

		// Handle normal response
		var usage *OpenAIUsage
		var firstTokenMs *int
		responseID := ""
		imageCount := 0
		searchCount := 0
		var imageOutputSizes []string
		var delivery *failedDeliveryReceipt
		var deliveryErr error
		if reqStream {
			var commit func()
			if account.Platform == PlatformOpenAI && !isExplicitOpenAICompactContext(c) && (len(body) >= largeOpenAIRequestBytes || onCommit != nil) {
				commit = func() {
					// Response.Request and transport clones share this reader. Do
					// not mutate the http.Request while net/http might still use it.
					body, canonicalImageIntentBody, rejectedFieldRetryState, segments = nil, nil, nil, nil
					retryFrame.clear()
					requestView = openAIRequestView{}
					if commitOpenAIUploads(upstreamReq, resp.Request) {
						releasePatchedBodyMemory()
					}
					if onCommit != nil {
						onCommit()
					}
				}
			}
			streamResult, err := s.handleStreamingResponseWithReasoning(ctx, resp, c, account, startTime, originalModel, upstreamModel, reasoningEffortValue, commit)
			if err != nil {
				// #8933: the upstream stream was reset after the connection was
				// established but before any byte reached the client. Replay once on
				// the same account; the reset is a transport incident, not an account
				// failure, so no failover/health bookkeeping is involved.
				var resetFailoverErr *UpstreamFailoverError
				if body != nil && !connectionResetRetryUsed && errors.As(err, &resetFailoverErr) && openAIUpstreamResetRetryAllowed(
					c, upstreamReq, ctx, attemptOutputSizeBefore, resetFailoverErr.ConnectionResetBeforeOutput,
				) {
					connectionResetRetryUsed = true
					retryFrame.allowReset()
					logger.LegacyPrintf("service.openai_gateway", "[OpenAI] Retrying once on the same account after upstream stream connection reset before any client output (account: %s): %v", account.Name, err)
					continue
				}
				if signal, ok := asOpenAICompactFallbackSignal(err); ok && body != nil {
					if retryBody, fallbackModel, retry := s.prepareOpenAICompactFallbackRetry(
						c, account, requestedModel, body, http.StatusBadRequest, signal.message, signal.payload, compactModelFallbackRetried,
					); retry {
						if retryBody, err = withCompactFallbackInstructions(retryBody, liteFallbackInstructions); err != nil {
							return nil, fmt.Errorf("set compact fallback instructions: %w", err)
						}
						s.appendOpenAICompactFallbackRetryOps(c, account, resp, signal.payload, signal.message, false)
						body = retryBody
						requestView = newOpenAIRequestView(body)
						upstreamModel = fallbackModel
						compactModelFallbackRetried = true
						SetOpsUpstreamModel(c, fallbackModel)
						continue
					}
					closeResponseBody()
					compactResp, compactBody := openAICompactFallbackErrorResponse(resp, signal)
					if s.shouldFailoverOpenAIUpstreamResponse(account, compactResp.StatusCode, signal.message, compactBody) {
						appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
							ProxyID:            opsUpstreamProxyID(account),
							ProxyName:          opsUpstreamProxyName(account),
							Platform:           account.Platform,
							AccountID:          account.ID,
							AccountName:        account.Name,
							UpstreamStatusCode: compactResp.StatusCode,
							UpstreamRequestID:  compactResp.Header.Get("x-request-id"),
							Kind:               "failover",
							Message:            signal.message,
						})
						shouldDisable := s.handleFailoverSideEffects(ctx, compactResp, account, compactBody, upstreamModel)
						return nil, s.newOpenAIAccountFailoverError(
							account, compactResp.StatusCode, compactResp.Header, compactBody, signal.message, shouldDisable,
							!shouldDisable && account.IsPoolMode() && (account.IsPoolModeRetryableStatus(compactResp.StatusCode) || isOpenAITransientProcessingError(compactResp.StatusCode, signal.message, compactBody)),
						)
					}
					return s.handleErrorResponse(ctx, compactResp, c, account, body, resolveOpenAIErrorSchedulingModel(billingModel, upstreamModel))
				}
				if streamResult == nil || streamResult.failedDelivery == nil {
					return nil, err
				}
				delivery, deliveryErr = streamResult.failedDelivery, err
			}
			usage = streamResult.usage
			firstTokenMs = streamResult.firstTokenMs
			responseID = strings.TrimSpace(streamResult.responseID)
			imageCount = streamResult.imageCount
			imageOutputSizes = streamResult.imageOutputSizes
			searchCount = streamResult.searchCount
		} else {
			nonStreamResult, err := s.handleNonStreamingResponse(ctx, resp, c, account, originalModel, upstreamModel)
			if err != nil {
				if signal, ok := asOpenAICompactFallbackSignal(err); ok {
					if retryBody, fallbackModel, retry := s.prepareOpenAICompactFallbackRetry(
						c, account, requestedModel, body, http.StatusBadRequest, signal.message, signal.payload, compactModelFallbackRetried,
					); retry {
						if retryBody, err = withCompactFallbackInstructions(retryBody, liteFallbackInstructions); err != nil {
							return nil, fmt.Errorf("set compact fallback instructions: %w", err)
						}
						s.appendOpenAICompactFallbackRetryOps(c, account, resp, signal.payload, signal.message, false)
						body = retryBody
						requestView = newOpenAIRequestView(body)
						upstreamModel = fallbackModel
						compactModelFallbackRetried = true
						SetOpsUpstreamModel(c, fallbackModel)
						continue
					}
				}
				return nil, err
			}
			usage = nonStreamResult.usage
			responseID = strings.TrimSpace(nonStreamResult.responseID)
			imageCount = nonStreamResult.imageCount
			imageOutputSizes = nonStreamResult.imageOutputSizes
			searchCount = nonStreamResult.searchCount
		}
		if deliveryErr == nil {
			s.bindHTTPResponseAccount(ctx, c, account, responseID)
		}

		// Extract and save Codex usage snapshot from response headers (for OAuth accounts).
		// 排除 spark 影子:其 codex_* 仅由 QueryUsage(/wham/usage bengalfox)更新(外审第7轮 P1)。
		if account.UsesOpenAICodexProtocol() && !account.IsShadow() {
			if snapshot := ParseCodexRateLimitHeaders(resp.Header); snapshot != nil {
				s.updateCodexUsageSnapshot(ctx, account.ID, snapshot)
			}
		} else if account.IsShadow() && account.ParentAccountID != nil {
			notifyOpenAIAutoReset(*account.ParentAccountID)
		}

		if usage == nil {
			usage = &OpenAIUsage{}
		}

		forwardResult := &OpenAIForwardResult{
			failedDelivery:                delivery,
			RequestID:                     resp.Header.Get("x-request-id"),
			UpstreamHeaders:               resp.Header,
			ResponseID:                    responseID,
			Usage:                         *usage,
			Model:                         originalModel,
			BillingModel:                  billingModel,
			UpstreamModel:                 upstreamModel,
			UpstreamResponseModel:         observedUpstreamResponseModel(c),
			UpstreamResponseModelConflict: observedUpstreamResponseModelConflict(c),
			UpstreamResponseServiceTier:   observedUpstreamResponseServiceTier(c),
			ServiceTier:                   resolvedOpenAIUpstreamServiceTier(c, serviceTier),
			ReasoningEffort:               reasoningEffort,
			Stream:                        reqStream,
			OpenAIWSMode:                  false,
			Duration:                      time.Since(startTime),
			FirstTokenMs:                  firstTokenMs,
		}
		if imageCount > 0 {
			forwardResult.ImageCount = imageCount
			forwardResult.ImageSize = imageSizeTier
			forwardResult.ImageInputSize = imageInputSize
			forwardResult.ImageOutputSizes = imageOutputSizes
			forwardResult.BillingModel = imageBillingModel
		}
		// Grok-native web_search / x_search / tool_search tool invocations (per-1k pricing).
		// Token cost still applies separately when usage is present; search is additive only
		// when search_price_per_1k is configured (nil price → $0 from CalculateSearchCost).
		if searchCount > 0 && account != nil && account.IsGrok() {
			forwardResult.SearchCount = searchCount
		}
		stampOpenAIResponsesUpstreamEndpoint(c, forwardResult)
		if delivery != nil && strings.TrimSpace(forwardResult.RequestID) == "" {
			forwardResult.RequestID = resolveUsageBillingRequestID(ctx, "")
		}
		return forwardResult, deliveryErr
	}
}

// Keep the original order: repair hosted tools, enforce the resolved model's
// ceiling, then order compaction after all orphan-output filtering and edits.
func finalizeOpenAIResponsesHistory(ctx context.Context, account *Account, model string, body []byte, compact, lite, validated bool) ([]byte, bool, error) {
	changed := false
	if !compact {
		repaired, edited, err := normalizeOpenAIOAuthWebSearchHistory(body, account, lite)
		if err != nil {
			return nil, false, err
		}
		if edited {
			body, changed = repaired, true
		}
	}
	capped, edited, err := enforceOpenAIGPT63PersistentCeilingFromContext(ctx, account, model, body)
	if err != nil {
		return nil, false, err
	}
	if edited {
		body, changed = capped, true
	}
	ordered, edited, err := normalizeCompactionTriggerInputOrderValidated(body, validated)
	if err != nil {
		return nil, false, fmt.Errorf("normalize compaction trigger order: %w", err)
	}
	if edited {
		return ordered, true, nil
	}
	return body, changed, nil
}

func shouldForwardOpenAIResponsesViaRawChatCompletions(account *Account) bool {
	if account == nil || account.Type != AccountTypeAPIKey {
		return false
	}
	if account.routesByModel() {
		// Model protocol_rules are the authority. Probe Extra must not collapse
		// Grok/GPT/Muse into Chat Completions.
		return false
	}
	if account.RoutesProtocolByInbound() {
		// 按入站协议分流的供应商（国产厂商等）：显式协议配置优先于异步探针
		// Extra；adaptive 仅在供应商有原生 Responses 端点时直转，否则回退
		// Chat Completions（如 GLM）。
		switch account.GetAPIProtocol() {
		case APIProtocolChatCompletions:
			return true
		case APIProtocolAdaptive:
			return !account.SupportsNativeCNResponses()
		default:
			return false
		}
	}
	if account.IsOllamaCloud() {
		// Ollama Cloud 无 protocol_rules：显式 CC 锁 CC，adaptive / responses
		// 走平台原生 Responses 端点（探针 Extra 不得把协议决策带偏）。
		switch account.GetAPIProtocol() {
		case APIProtocolChatCompletions:
			return true
		case APIProtocolAdaptive, APIProtocolResponses:
			return !account.SupportsNativeCNResponses()
		default:
			return false
		}
	}
	return !openai_compat.ShouldUseResponsesAPI(account.Extra)
}

func (s *OpenAIGatewayService) buildUpstreamRequest(ctx context.Context, c *gin.Context, account *Account, body []byte, token string, isStream bool, promptCacheKey string, isCodexCLI bool) (*http.Request, error) {
	return s.buildUpstreamRequestWithSegments(ctx, c, account, body, token, isStream, promptCacheKey, isCodexCLI, nil)
}

func (s *OpenAIGatewayService) buildUpstreamRequestWithSegments(ctx context.Context, c *gin.Context, account *Account, body []byte, token string, isStream bool, promptCacheKey string, isCodexCLI bool, segments *segmentedOpenAIBody) (*http.Request, error) {
	// Determine target URL based on account type
	var targetURL string
	switch account.Type {
	case AccountTypeOAuth:
		// OAuth accounts use ChatGPT internal API
		targetURL = chatgptCodexURL
	case AccountTypeSetupToken:
		if account.IsOpenAIOAuthLike() {
			targetURL = chatgptCodexURL
		} else {
			targetURL = openaiPlatformAPIURL
		}
	case AccountTypeAPIKey:
		// API Key accounts use Platform API or custom base URL
		baseURL := account.GetOpenAIBaseURL()
		if account.UsesNativeCNResponses() && account.IsAdaptiveAPIProtocol() {
			baseURL = account.GetCNProtocolBaseURL(APIProtocolResponses)
		}
		if baseURL == "" {
			if account.IsMultiProtocolAPIKey() {
				// 多协议网关缺 base 时必须显式失败：回落官方域名会把第三方 key
				// 明文发到 api.openai.com。
				return nil, fmt.Errorf("account %d has no openai responses base url", account.ID)
			}
			targetURL = openaiPlatformAPIURL
		} else {
			validatedURL, err := s.validateUpstreamBaseURL(baseURL)
			if err != nil {
				return nil, err
			}
			targetURL = buildOpenAIResponsesURLForPlatform(account.Platform, validatedURL)
		}
	case AccountTypeCPR:
		// CPR 中继：必须显式配置 base_url。这里**不能**回落到 openaiPlatformAPIURL——
		// 那会把 CPR 的 client key 当成 OpenAI API key 发给官方。
		baseURL := account.GetCPRGatewayBaseURL()
		if baseURL == "" {
			return nil, errors.New("cpr account requires credentials.base_url")
		}
		validatedURL, err := s.validateUpstreamBaseURL(baseURL)
		if err != nil {
			return nil, err
		}
		targetURL = buildOpenAIResponsesURL(validatedURL)
	default:
		targetURL = openaiPlatformAPIURL
	}
	targetURL = appendOpenAIResponsesRequestPathSuffix(targetURL, openAIResponsesRequestPathSuffix(c))

	// 线协议按出站端点判定，而自建图片请求由调用方在本函数返回后改写 URL。
	// wireTargetURL 只喂给按路径分流的字段序/压缩，不影响 http.NewRequest 用的 targetURL。
	wireTargetURL := targetURL
	if override := openAIImagesWireTarget(ctx); override != "" {
		wireTargetURL = override
	}

	// DeepSeek / Kimi / Ollama Cloud 原生 Responses 端点为无状态实现：强制
	// store=false、清除 previous_response_id；携带 conversation 时显式 400。
	body, err := normalizeDeepSeekResponsesRequestBody(account, body)
	if err != nil {
		var statelessErr *openAIResponsesStatelessFieldError
		if errors.As(err, &statelessErr) {
			respondOpenAIStatelessFieldError(c, statelessErr)
		}
		return nil, err
	}

	// Ollama Cloud 请求期定价预检：未定价模型在构造上游请求（即任何上游 I/O）之前
	// 显式 400，且 400 已由 helper 写出。非 UpstreamFailoverError ⇒ 不换号、不写账号处置。
	if err := s.enforceOllamaCloudRequestPricingPreflight(ctx, c, account, body); err != nil {
		return nil, err
	}

	body, err = filterCodexCompactAccessPrograms(c, account, body)
	if err != nil {
		return nil, fmt.Errorf("filter compact access programs: %w", err)
	}

	// Some Responses clients add or restore client-only tools while the request
	// is being normalized. Re-run the protocol adapter immediately before
	// serialization so function-only OpenCode Go upstreams never receive
	// tools[].type="custom", including on failover/replay requests.
	if !isOpenAIResponsesCompactPath(c) && account != nil && account.IsOpenCodeGo() {
		finalBody, finalizeErr := finalizeOpenAIResponsesBodyForFunctionUpstream(c, account, body, false)
		if finalizeErr != nil {
			return nil, finalizeErr
		}
		body = finalBody
		if sanitizedBody, sanitizeErr := sanitizeOpenCodeGoResponsesUnsupportedFields(account, body); sanitizeErr != nil {
			return nil, fmt.Errorf("sanitize OpenCode Go Responses body at final egress: %w", sanitizeErr)
		} else {
			body = sanitizedBody
		}
	}

	body, wireBody, contentEncoding, err := finalizeCodexWireBody(ctx, c, account, wireTargetURL, body)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", targetURL, bytes.NewReader(wireBody))
	if err != nil {
		return nil, err
	}
	// A large device-profile request can shrink below the upload threshold.
	// Keep its replay handle subject to the same visible-output commit.
	if isStream && contentEncoding != "" && len(body) >= largeOpenAIRequestBytes {
		bindOpenAIStreamUpload(req, wireBody)
	} else if isStream {
		bindLargeOpenAIUpload(req, wireBody)
	}
	if contentEncoding != "" {
		req.Header.Set("Content-Encoding", contentEncoding)
	}
	req = req.WithContext(WithHTTPUpstreamProfile(req.Context(), HTTPUpstreamProfileOpenAI))

	// Build authentication for this request. Agent Identity signs a fresh
	// assertion here; OAuth/PAT/API-key keep their existing Bearer behavior.
	authHeaders, err := s.buildOpenAIAuthenticationHeaders(ctx, account, token)
	if err != nil {
		return nil, fmt.Errorf("build openai authentication headers: %w", err)
	}
	for key, values := range authHeaders {
		for _, value := range values {
			req.Header.Add(key, value)
		}
	}

	// Set headers specific to OAuth accounts (ChatGPT internal API)
	if account.UsesOpenAICodexProtocol() {
		// Required: set Host for ChatGPT API (must use req.Host, not Header.Set)
		req.Host = "chatgpt.com"
		if err := resolveAndSetOpenAIChatGPTAccountHeaders(ctx, s.accountRepo, req.Header, account); err != nil {
			return nil, fmt.Errorf("resolve chatgpt account headers: %w", err)
		}
	}

	// Whitelist passthrough headers
	for key, values := range c.Request.Header {
		lowerKey := strings.ToLower(key)
		if openaiAllowedHeaders[lowerKey] {
			for _, v := range values {
				req.Header.Add(key, v)
			}
		}
	}
	if account.UsesOpenAICodexProtocol() {
		// 桥的判定：/v1/messages 入口置位的上下文键，或请求体里的桥标记（两层 sub2api 串联时前一层的桥
		// 请求直连到这里的 /v1/responses）。双开账号不按请求体嗅探：真客户端每条 /responses 都无条件带
		// originator / version，出站身份不能随请求体内容（<todo-guard> 字面量、anthropic-* 缓存键）变形。
		compatMessagesBridge := isOpenAICompatMessagesBridgeContext(c)
		if !compatMessagesBridge && !codexDeviceWireProfileEnabled(c, account) {
			if segments != nil {
				compatMessagesBridge = segments.hasBridgeMarker()
			} else {
				compatMessagesBridge = isOpenAICompatMessagesBridgeBody(body)
			}
		}
		// 清除客户端透传的 session 头，后续用隔离后的值重新设置，防止跨用户会话碰撞。
		clientConversationID := strings.TrimSpace(req.Header.Get("conversation_id"))
		req.Header.Del("conversation_id")
		req.Header.Del("session_id")

		if compatMessagesBridge {
			req.Header.Del("OpenAI-Beta")
			req.Header.Del("originator")
		} else {
			stripOpenAILegacyResponsesBeta(req.Header)
			req.Header.Set("originator", resolveOpenAIUpstreamOriginator(c, isCodexCLI))
		}
		apiKeyID := getAPIKeyIDFromContext(c)
		if isOpenAIResponsesCompactPath(c) {
			req.Header.Set("accept", "application/json")
			if req.Header.Get("version") == "" {
				req.Header.Set("version", CodexCanonicalClientVersion())
			}
			compactSession := resolveOpenAICompactSessionID(c)
			req.Header.Set("session_id", isolateOpenAIUpstreamSessionID(apiKeyID, codexAccountIdentitySource(c, account), compactSession))
		} else {
			req.Header.Set("accept", "text/event-stream")
		}
		if promptCacheKey != "" {
			isolated := isolateOpenAIUpstreamSessionID(apiKeyID, codexAccountIdentitySource(c, account), promptCacheKey)
			// 双开兼容桥的连字符会话头不在这里写：桥在入站侧合成了客户端原始身份（openai_compat_bridge_identity.go），
			// session-id / thread-id 由收敛投影按入站头派生，这个下划线别名随后被它删掉——与真客户端请求同一条路。
			req.Header.Set("session_id", isolated)
			if !compatMessagesBridge || clientConversationID != "" {
				req.Header.Set("conversation_id", isolated)
			}
		}
	} else if isOpenAIResponsesCompactPath(c) {
		// compact 上游是 unary JSON 协议：API-key 账号也显式声明 Accept，
		// 避免 OpenAI 兼容网关按 SSE 返回（#3777 期望行为 4）。
		req.Header.Set("accept", "application/json")
	}

	// Apply custom User-Agent if configured
	customUA := account.GetOpenAIUserAgent()
	if customUA != "" {
		req.Header.Set("user-agent", customUA)
	}

	// 若开启 ForceCodexCLI，则强制将上游 User-Agent 伪装为规范 Codex 身份。
	// 用于网关未透传/改写 User-Agent 时，仍能命中 Codex 侧识别逻辑。
	if s.cfg != nil && s.cfg.Gateway.ForceCodexCLI {
		req.Header.Set("user-agent", CodexCanonicalUserAgent())
	}

	// 账号 namespace 不改变客户端身份基数，但确保 scheduler failover 后不会把
	// 同一组 Codex IDs 发送给另一份 OAuth 凭据。可选指纹收敛随后仍可覆盖这些值。
	applyCodexAccountIdentityHeaders(req.Header, codexAccountIdentitySource(c, account), getAPIKeyIDFromContext(c))

	// 指纹收敛：使用 Forward() 中预计算的收敛 ID 改写出站头，与请求体使用同一份 IDs。
	applyStagedCodexFingerprintHeaders(c, account, req.Header)
	applyCodexFingerprintConvergenceHeaders(c, codexAccountIdentitySource(c, account), req.Header)

	// 终态收口：强制统一 OAuth 出站身份（User-Agent / originator / version 同源自洽）。
	// 客户端自报身份不参与构造，浏览器型 UA 也因此不会再到达上游（原浏览器 UA 兜底已被吸收）。
	if account.UsesOpenAICodexProtocol() {
		enforceCodexIdentityHeadersWithUA(req.Header, s.codexIdentityOverrideUA(account))
	}

	// Ensure required headers exist
	if req.Header.Get("content-type") == "" {
		req.Header.Set("content-type", "application/json")
	}

	// 官方 OpenCode / Command Code 上游收敛为规范客户端 UA：客户端透传的编程库
	// UA 会命中其前置 Cloudflare bot 拦截（CF 1010/403），并被计入账号 403 strike。
	applyOpenCodeUpstreamUserAgent(account, targetURL, req.Header)

	// 账号级请求头覆写（仅 openai api_key 账号启用时生效；OAuth 路径 no-op）
	account.ApplyHeaderOverrides(req.Context(), req.Header)
	applyOpenCodeSessionHeader(c, account, targetURL, req.Header, body, openCodeSessionHintBody(promptCacheKey))
	// x-codex-beta-features：按真实 Codex 的会话级行为补注（在账号级覆写之后，
	// 保证不被覆盖丢失）。
	applyOpenAICodexBetaFeatures(c, account, req.Header)
	if segments != nil {
		setOpenAICodexRoutingHint(req.Header, account, segments.model, "")
	} else {
		setOpenAICodexRoutingHintFromBody(req.Header, account, body)
	}
	applyCodexDeviceWireProfile(c, account, req.Header, false)
	alignCodexTurnMetadataExecutionHeader(c, account, wireTargetURL, req.Header, body)
	if segments != nil {
		logOpenAIRoutingDiagnostics(ctx, account, "http", segments.model, "", req.Header.Get(openAICodexRoutingHintHeader) != "", "not_applicable")
	} else {
		logOpenAIRoutingDiagnosticsFromBody(ctx, account, "http", req.Header, body, "not_applicable")
	}

	if err := applyMappedGPT55LiteCompatibility(req, account, body); err != nil {
		return nil, err
	}
	if segments != nil && !segments.bind(req) {
		_ = req.Body.Close()
		return nil, errSegmentWireChanged
	}

	// 侧信道：按真客户端节奏补一条只读 GET settings/user（openai_codex_side_calls.go）。
	// 异步执行，读已定稿的身份头，不改本请求。
	s.scheduleCodexSideCalls(c, account, req)
	return req, nil
}

// codexIdentityOverrideUA 返回账号级显式配置的出站 User-Agent，供强制统一身份时作为覆写来源。
// ForceCodexCLI 语义是「强制使用 Codex CLI 身份」，等价于使用网关规范身份，故返回空串；
// 该优先级与历史行为一致（ForceCodexCLI 在账号自定义 UA 之后生效）。
func (s *OpenAIGatewayService) codexIdentityOverrideUA(account *Account) string {
	if s != nil && s.cfg != nil && s.cfg.Gateway.ForceCodexCLI {
		return ""
	}
	return account.GetOpenAIUserAgent()
}

// Header-only clients can have sticky scheduling without an upstream cache
// identity. Only use explicit session headers, never a content or request ID.
func responsesHeaderPromptCacheKey(c *gin.Context, apiKeyID int64) string {
	if apiKeyID <= 0 || GetOpenAIClientTransport(c) != OpenAIClientTransportHTTP || c.Request == nil || c.Request.URL == nil ||
		!strings.HasSuffix(strings.TrimRight(c.Request.URL.Path, "/"), "/responses") {
		return ""
	}
	session := sanitizeSessionID(explicitOpenAIHeaderSessionID(c))
	if session == "" {
		return ""
	}
	return deriveStableUUIDv4(fmt.Sprintf("sub2api:responses-cache:v1:%d:%s", apiKeyID, session))
}
