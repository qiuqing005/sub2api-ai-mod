package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/Wei-Shaw/sub2api/internal/pkg/claude"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/util/responseheaders"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"go.uber.org/zap"
)

// resolveAnthropicResponsesModel returns the upstream model that a Responses
// request for requestedModel is sent to on this account.
func resolveAnthropicResponsesModel(account *Account, requestedModel string) string {
	mappedModel := requestedModel
	if account.Type == AccountTypeAPIKey || account.Type == AccountTypeServiceAccount {
		mappedModel = account.GetMappedModel(requestedModel)
	}
	if mappedModel == requestedModel && account.Platform == PlatformAnthropic && account.Type == AccountTypeServiceAccount {
		normalized := normalizeVertexAnthropicModelID(claude.NormalizeModelID(requestedModel))
		if normalized != requestedModel {
			mappedModel = normalized
		}
	} else if mappedModel == requestedModel && account.Platform == PlatformAnthropic && account.Type != AccountTypeAPIKey {
		normalized := claude.NormalizeModelID(requestedModel)
		if normalized != requestedModel {
			mappedModel = normalized
		}
	}
	return mappedModel
}

// ForwardAsResponses accepts an OpenAI Responses API request body, converts it
// to Anthropic Messages format, forwards to the Anthropic upstream, and converts
// the response back to Responses format. This enables OpenAI Responses API
// clients to access Anthropic models through Anthropic platform groups.
//
// The method follows the same pattern as OpenAIGatewayService.ForwardAsAnthropic
// but in reverse direction: Responses → Anthropic upstream → Responses.
func (s *GatewayService) ForwardAsResponses(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	body []byte,
	parsed *ParsedRequest,
) (*ForwardResult, error) {
	startTime := time.Now()
	if err := rejectGeminiAccountOnAnthropicChain(account); err != nil {
		return nil, err
	}

	// Legacy messages need the final upstream model to decide which history to keep.
	ingressModel := resolveAnthropicResponsesModel(account, gjson.GetBytes(body, "model").String())
	normalizedBody, normalized, err := normalizeOpenAIResponsesLegacyIngressForUpstream(s.cfg, body, ingressModel)
	if err != nil {
		return nil, err
	}
	if normalized {
		body = normalizedBody
	}

	// 1. Lower Codex client-side tools to function tools understood by Anthropic.
	conversion := s.newClaudeCachePrefix(ctx, account, body, false)
	adaptedBody, clientToolMapping, err := adaptResponsesClientToolsWithPrefix(body, conversion)
	if err != nil {
		return nil, fmt.Errorf("adapt responses client tools: %w", err)
	}

	// 2. Parse Responses request
	var responsesReq apicompat.ResponsesRequest
	if err := json.Unmarshal(adaptedBody, &responsesReq); err != nil {
		return nil, fmt.Errorf("parse responses request: %w", err)
	}
	originalModel := responsesReq.Model
	clientStream := responsesReq.Stream

	// 3. Convert Responses → Anthropic
	// Resolve the final upstream model before model-specific conversion.
	mappedModel := resolveAnthropicResponsesModel(account, originalModel)
	if err := validateClaude55Request(body, mappedModel); err != nil {
		writeResponsesError(c, http.StatusBadRequest, "invalid_request_error", err.Error())
		return nil, err
	}
	responsesReq.Model = mappedModel
	prefix := s.claudeCachePrefixFor(ctx, c, account, mappedModel, conversion)
	anthropicReq, err := apicompat.ResponsesToAnthropicRequestWithPrefix(&responsesReq, prefix.conversion)
	if err != nil {
		if isClaude55SignedThinkingModel(mappedModel) {
			writeResponsesError(c, http.StatusBadRequest, "invalid_request_error", err.Error())
		}
		return nil, fmt.Errorf("convert responses to anthropic: %w", err)
	}

	// 3. Force upstream streaming (Anthropic works best with streaming)
	anthropicReq.Stream = true
	reqStream := true

	logger.L().Debug("gateway forward_as_responses: model mapping applied",
		zap.Int64("account_id", account.ID),
		zap.String("original_model", originalModel),
		zap.String("mapped_model", mappedModel),
		zap.Bool("client_stream", clientStream),
	)

	// 5. Marshal Anthropic request body
	anthropicBody, err := json.Marshal(anthropicReq)
	if err != nil {
		return nil, fmt.Errorf("marshal anthropic request: %w", err)
	}

	// 6. Apply Claude Code mimicry for OAuth accounts (non-Claude-Code endpoints).
	// OpenAI Responses 协议进来的请求永远不是 Claude Code 客户端，所以对 OAuth 账号
	// 必须完整执行 /v1/messages 主路径上的伪装链路（system 重写 + normalize + metadata 注入），
	// 否则会被 Anthropic 判为第三方应用并扣 extra usage。
	// 见 applyClaudeCodeOAuthMimicryToBody 的 godoc。
	isClaudeCode := false
	shouldMimicClaudeCode := account.IsOAuth() && !isClaudeCode

	if shouldMimicClaudeCode {
		anthropicBody = s.applyClaudeBridgeOAuth(ctx, c, account, anthropicBody, anthropicReq.System, mappedModel, prefix)
	}

	// 7. Enforce cache_control block limit and TTL ordering.
	anthropicBody = enforceCacheControlLimit(anthropicBody)

	// 8. Get access token
	token, tokenType, err := s.GetAccessToken(ctx, account)
	if err != nil {
		return nil, fmt.Errorf("get access token: %w", err)
	}

	// 9. Get proxy URL
	proxyURL := ""
	if account.ProxyID != nil && account.Proxy != nil {
		proxyURL = account.Proxy.URL()
	}

	// Buffered Responses still use SSE upstream. An opted-in non-streaming
	// client has a single transport drain budget across headers and body.
	var upstreamCtx context.Context
	stopHeaderCancellation := func() bool { return false }
	if drain, managed := nonStreamDrainPolicyFromContext(ctx); !clientStream && managed {
		upstreamCtx = ctx
		if drain != nil {
			upstreamCtx = drain.detach(ctx)
		}
	} else {
		var cancelUpstream context.CancelFunc
		upstreamCtx, cancelUpstream = context.WithCancel(context.WithoutCancel(ctx))
		defer cancelUpstream()
		stopHeaderCancellation = context.AfterFunc(ctx, cancelUpstream)
		defer stopHeaderCancellation()
	}
	// Retry once only when a concurrent refresh has already rotated the token.
	var upstreamReq *http.Request
	var forwardedBody []byte
	var resp *http.Response
	for retriedRotatedToken := false; ; {
		upstreamReq, forwardedBody, err = s.buildUpstreamRequestWithPrefix(upstreamCtx, c, account, anthropicBody, token, tokenType, mappedModel, reqStream, shouldMimicClaudeCode, prefix)
		if err != nil {
			return nil, fmt.Errorf("build upstream request: %w", err)
		}
		upstreamStarted := time.Now()
		SetOpsLatencyMs(c, OpsPreUpstreamLatencyMsKey, upstreamStarted.Sub(startTime).Milliseconds())
		resp, err = observeHTTPUpstream(c, s.httpUpstream).DoWithTLS(upstreamReq, proxyURL, account.ID, account.Concurrency, s.tlsFPProfileService.ResolveTLSProfile(account))
		if err != nil {
			if resp != nil && resp.Body != nil {
				_ = resp.Body.Close()
			}
			return nil, s.handleUpstreamTransportError(ctx, c, account, err, OpsUpstreamErrorEvent{
				UpstreamURL: safeUpstreamURL(upstreamReq.URL.String()),
			})
		}
		if resp.StatusCode == http.StatusUnauthorized && !retriedRotatedToken && (clientStream || ctx.Err() == nil) {
			if rotatedToken := s.rotatedClaudeAccessToken(ctx, account, token); rotatedToken != "" {
				_ = resp.Body.Close()
				token = rotatedToken
				retriedRotatedToken = true
				continue
			}
		}
		stopHeaderCancellation()
		MarkOpsUpstreamHeadersReceived(c)
		break
	}
	defer func() { _ = resp.Body.Close() }()

	// Bill the final Anthropic effort after conversion and account normalization.
	// Claude 5.5 preserves xhigh as distinct from max.
	reasoningEffort := NormalizeClaudeOutputEffort(gjson.GetBytes(forwardedBody, "output_config.effort").String())
	reasoningEffort = ApplyThinkingEnabledFallback(reasoningEffort, forwardedBody, mappedModel)
	RecordOpsSlowUpstreamOptions(c, forwardedBody, clientStream)

	if err := s.checkClaudeUpstreamSizeError(c, account, resp, upstreamReq, forwardedBody); err != nil {
		return nil, err
	}

	// 12. Handle error response with failover
	if resp.StatusCode >= 400 {
		respBody, _ := s.readUpstreamErrorBody(resp)
		_ = resp.Body.Close()
		resp.Body = io.NopCloser(bytes.NewReader(respBody))

		upstreamMsg := strings.TrimSpace(extractUpstreamErrorMessage(respBody))
		upstreamMsg = sanitizeUpstreamErrorMessage(upstreamMsg)

		safeguardHit := MarkClaudeSafeguardError(c, claudeAccountPlatform(account), resp.StatusCode, respBody, nil)

		// Apply account policies even for statuses outside the default failover list.
		shouldDisable := false
		if !safeguardHit && s.rateLimitService != nil {
			shouldDisable = s.rateLimitService.HandleUpstreamError(ctx, account, resp.StatusCode, resp.Header, respBody, mappedModel)
		}
		if !safeguardHit && (shouldDisable || s.shouldFailoverUpstreamError(resp.StatusCode)) {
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
			})
			return nil, &UpstreamFailoverError{
				StatusCode:             resp.StatusCode,
				ResponseBody:           respBody,
				RetryableOnSameAccount: !shouldDisable && account.IsPoolMode() && account.IsPoolModeRetryableStatus(resp.StatusCode),
			}
		}

		// Non-failover error: keep the upstream status in Ops, but do not leak
		// upstream-only statuses or messages (for example 410 Gone from a
		// migrated base URL) to the client. Configured passthrough rules win.
		setOpsUpstreamError(c, resp.StatusCode, upstreamMsg, "")
		appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
			ProxyID:            opsUpstreamProxyID(account),
			ProxyName:          opsUpstreamProxyName(account),
			Platform:           account.Platform,
			AccountID:          account.ID,
			AccountName:        account.Name,
			UpstreamStatusCode: resp.StatusCode,
			UpstreamRequestID:  resp.Header.Get("x-request-id"),
			Kind:               "http_error",
			Message:            upstreamMsg,
		})
		if status, errType, errMsg, matched := applyErrorPassthroughRule(
			c, account.Platform, resp.StatusCode, respBody,
			http.StatusBadGateway, "server_error", "Upstream request failed",
		); matched {
			writeResponsesError(c, status, errType, errMsg)
			return nil, fmt.Errorf("upstream error: %d (passthrough rule matched)", resp.StatusCode)
		}

		statusCode, message := mapCompatClientError(resp.StatusCode, upstreamMsg)
		if account != nil && account.IsBedrock() && isBedrockContentFilterError(resp.StatusCode, respBody) && upstreamMsg != "" {
			statusCode, message = http.StatusBadRequest, upstreamMsg
		}
		errCode := "server_error"
		if statusCode == http.StatusBadRequest && GetOpsCyberPolicy(c) != nil {
			errCode = "invalid_request_error"
		}
		writeResponsesError(c, statusCode, errCode, message)
		return nil, fmt.Errorf("upstream error: %d %s", resp.StatusCode, upstreamMsg)
	}

	if resp.StatusCode >= 200 && resp.StatusCode < 300 && s.rateLimitService != nil && account.IsAnthropicOAuthOrSetupToken() {
		s.rateLimitService.UpdateSessionWindow(ctx, account, resp.Header)
	}

	// 13. Handle normal response (convert Anthropic → Responses)
	var result *ForwardResult
	var handleErr error
	if clientStream {
		writerSizeBeforeStream := c.Writer.Size()
		result, handleErr = s.handleResponsesStreamingResponse(resp, c, originalModel, mappedModel, reasoningEffort, startTime, clientToolMapping)
		var sseErr *sseStreamErrorEventError
		switch {
		case errors.As(handleErr, &sseErr):
			var partialUsage *ClaudeUsage
			if result != nil {
				partialUsage = &result.Usage
			} else if sseErr.ObservedUsage != nil {
				partialUsage = sseErr.ObservedUsage
			}
			if MarkClaudeSafeguardError(c, claudeAccountPlatform(account), http.StatusOK, []byte(sseErr.RawData), partialUsage) {
				msg := ""
				if mark := GetOpsCyberPolicy(c); mark != nil {
					msg = mark.Message
				}
				if msg == "" {
					msg = "Request blocked by upstream safeguards"
				}
				setOpsUpstreamError(c, http.StatusBadRequest, msg, truncateString(sseErr.RawData, 2048))
				if c.Writer.Size() == writerSizeBeforeStream {
					writeResponsesError(c, http.StatusBadRequest, "invalid_request_error", msg)
				}
				return result, fmt.Errorf("claude safeguard: %s", msg)
			}
			return nil, s.sseStreamErrorEventFailover(ctx, c, account, resp, sseErr.RawData, mappedModel, c.Writer.Size() != writerSizeBeforeStream)
		case errors.Is(handleErr, errAnthropicNativeStreamIdle) && s.rateLimitService != nil:
			s.rateLimitService.HandleStreamTimeout(ctx, account, originalModel)
		}
	} else {
		result, handleErr = s.handleResponsesBufferedStreamingResponse(resp, c, originalModel, mappedModel, reasoningEffort, startTime, clientToolMapping)
	}

	if result != nil {
		UpdateOpsCyberPolicyUsage(c, result.Usage.InputTokens+result.Usage.CacheCreationInputTokens+result.Usage.CacheReadInputTokens, result.Usage.OutputTokens)
	}
	return result, handleErr
}

// Keep caller instructions as system blocks after the configured OAuth
// preamble. Passing them to the legacy rewriter would create a synthetic
// user/assistant pair and collapse their individual cache breakpoints.
func (s *GatewayService) applyClaudeBridgeOAuth(ctx context.Context, c *gin.Context, account *Account, body []byte, system json.RawMessage, model string, prefix claudeCachePrefix) []byte {
	if prefix.conversion == nil {
		return s.applyClaudeCodeOAuthMimicryToBody(ctx, c, account, body, system, model)
	}
	if len(system) > 0 {
		body, _ = deleteJSONPathBytes(body, "system")
	}
	body = s.applyClaudeCodeOAuthMimicryToBody(ctx, c, account, body, nil, model)
	if prefix.conversion.UsedTools && c != nil {
		body = rewriteClaudeInlineToolNames(body, toolNameRewriteFromContext(c))
	}
	if len(system) == 0 {
		return body
	}
	var blocks [][]byte
	for _, block := range gjson.GetBytes(body, "system").Array() {
		blocks = append(blocks, []byte(block.Raw))
	}
	for _, block := range gjson.ParseBytes(system).Array() {
		blocks = append(blocks, []byte(block.Raw))
	}
	body, _ = setJSONRawBytes(body, "system", buildJSONArrayRaw(blocks))
	return body
}

// A top-level tool may be replaced later in the same history. The OAuth
// mapper already rewrote its uses and choice; keep both sides of the change
// consistent without renaming keys inside the input schema.
func rewriteClaudeInlineToolNames(body []byte, rw *ToolNameRewrite) []byte {
	if rw == nil {
		return body
	}
	for i, msg := range gjson.GetBytes(body, "messages").Array() {
		if msg.Get("role").String() != "system" {
			continue
		}
		for j, block := range msg.Get("content").Array() {
			var field string
			switch block.Get("type").String() {
			case "tool_addition":
				field = "tool.definition.name"
			case "tool_removal":
				field = "tool.name"
			default:
				continue
			}
			if alias := rw.Forward[block.Get(field).String()]; alias != "" {
				body, _ = setJSONValueBytes(body, fmt.Sprintf("messages.%d.content.%d.%s", i, j, field), alias)
			}
		}
	}
	return body
}

func adaptResponsesClientToolsForAnthropic(body []byte) ([]byte, apicompat.ResponsesClientToolMapping, error) {
	return adaptResponsesClientToolsWithPrefix(body, nil)
}

func adaptResponsesClientToolsWithPrefix(body []byte, prefix *apicompat.ClaudeCachePrefix) ([]byte, apicompat.ResponsesClientToolMapping, error) {
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var requestBody map[string]any
	if err := decoder.Decode(&requestBody); err != nil {
		return body, apicompat.ResponsesClientToolMapping{}, err
	}
	lift := liftResponsesAdditionalTools
	if prefix != nil {
		lift = prefix.LiftAdditionalTools
	}
	additionalToolsChanged, err := lift(requestBody)
	if err != nil {
		return body, apicompat.ResponsesClientToolMapping{}, err
	}

	mapping, changed, err := apicompat.AdaptResponsesClientTools(requestBody)
	if err != nil {
		return body, apicompat.ResponsesClientToolMapping{}, err
	}
	changed = changed || additionalToolsChanged
	if !changed {
		return body, mapping, nil
	}
	rebuilt, err := json.Marshal(requestBody)
	if err != nil {
		return body, apicompat.ResponsesClientToolMapping{}, err
	}
	return rebuilt, mapping, nil
}

func liftResponsesAdditionalTools(requestBody map[string]any) (bool, error) {
	input, ok := requestBody["input"].([]any)
	if !ok {
		return false, nil
	}

	tools, _ := requestBody["tools"].([]any)
	kept := make([]any, 0, len(input))
	changed := false
	for _, raw := range input {
		item, ok := raw.(map[string]any)
		if !ok || strings.TrimSpace(fmt.Sprint(item["type"])) != "additional_tools" {
			kept = append(kept, raw)
			continue
		}
		additional, ok := item["tools"].([]any)
		if !ok {
			return false, fmt.Errorf("additional_tools.tools must be an array")
		}
		tools = append(tools, additional...)
		changed = true
	}
	if !changed {
		return false, nil
	}
	requestBody["tools"] = tools
	requestBody["input"] = kept
	return true, nil
}

// ExtractResponsesReasoningEffortFromBody reads Responses API reasoning.effort
// and normalizes it for usage logging.
func ExtractResponsesReasoningEffortFromBody(body []byte, modelCandidates ...string) *string {
	model := firstNonEmpty(modelCandidates...)
	if model == "" {
		model = strings.TrimSpace(gjson.GetBytes(body, "model").String())
	}
	if _, inputEffort := latestResponsesInputEffort(body, recognizedResponsesEffort(model)); inputEffort != "" {
		normalized := normalizeOpenAIUsageReasoningEffort(inputEffort, model)
		if normalized == "" {
			return nil
		}
		return &normalized
	}
	if hasGPT63ModelCandidate(model) && hasResponsesExperimentalPersistent(body) {
		value := ReasoningEffortPersistent
		return &value
	}
	raw := strings.TrimSpace(gjson.GetBytes(body, "reasoning.effort").String())
	if raw == "" {
		raw = strings.TrimSpace(gjson.GetBytes(body, "reasoning_effort").String())
	}
	if raw == "" {
		return nil
	}
	normalized := normalizeOpenAIUsageReasoningEffort(raw, model)
	if normalized == "" {
		return nil
	}
	return &normalized
}

// Only the native cumulative read snapshot can replace an earlier input or
// write count with zero. Other providers use zeros as unchanged placeholders.
func nativeClaudeCacheSnapshot(models []string, read int) bool {
	return read > 0 && len(models) > 0 && strings.HasPrefix(strings.ToLower(models[0]), "claude")
}

func (u *ClaudeUsage) resetCacheCreation() {
	u.CacheCreationInputTokens, u.CacheCreation5mTokens, u.CacheCreation1hTokens = 0, 0, 0
	u.cacheCreationInputTokensPresent = true
	u.cacheCreationInputTokensFromDetails = false
}

func mergeAnthropicUsage(dst *ClaudeUsage, src apicompat.AnthropicUsage, models ...string) {
	if dst == nil {
		return
	}

	cacheReadTokens := max(src.CacheReadInputTokens, 0)
	hasCacheReadTokens := src.CacheReadInputTokensPresent || src.CacheReadInputTokens != 0
	if cacheReadTokens == 0 && (src.CachedTokensPresent || src.CachedTokens != 0) {
		cacheReadTokens = max(src.CachedTokens, 0)
		hasCacheReadTokens = true
	}
	if cacheReadTokens == 0 && src.PromptTokensDetails != nil && (src.PromptTokensDetails.CachedTokensPresent || src.PromptTokensDetails.CachedTokens != 0) {
		cacheReadTokens = max(src.PromptTokensDetails.CachedTokens, 0)
		hasCacheReadTokens = true
	}
	if cacheReadTokens == 0 && src.PromptCacheHitTokens != nil {
		cacheReadTokens = max(*src.PromptCacheHitTokens, 0)
		hasCacheReadTokens = true
	}
	corrected := nativeClaudeCacheSnapshot(models, src.CacheReadInputTokens)
	if corrected && src.HasCacheCreationInputTokens() && src.CacheCreationInputTokens == 0 {
		dst.resetCacheCreation()
	}
	mergeAnthropicCacheCreationUsage(dst, src)

	// Some Anthropic-compatible providers retain OpenAI-style prompt/cache
	// fields. Prefer those authoritative totals or hit/miss buckets over the
	// overloaded input_tokens field. This covers Kimi's changing stream
	// semantics as well as GLM/DeepSeek cache aliases.
	if src.PromptTokens <= 0 && src.PromptCacheHitTokens == nil && src.PromptCacheMissTokens == nil && !dst.promptTotalPresent {
		// Without an authoritative prompt total or miss bucket, input_tokens is
		// provider-specific: it may already be the uncached bucket, or it may be
		// a total from an earlier event. Do not infer a subtraction merely because
		// a later event contains cache buckets; that would corrupt providers whose
		// stream uses independent input and cache fields.
		// Some compatible providers send zero as an unchanged input bucket.
		// Native Claude cumulative usage distinguishes explicit zero from omission.
		if src.InputTokens > 0 || (corrected && src.HasInputTokens()) {
			dst.InputTokens = src.InputTokens
		}
	}
	if hasCacheReadTokens && (cacheReadTokens > 0 || dst.CacheReadInputTokens <= 0) {
		dst.CacheReadInputTokens = cacheReadTokens
	}
	normalizeAnthropicPromptTotal(dst, src.PromptTokens, src.PromptCacheMissTokens)
	if src.OutputTokens > 0 || (corrected && src.HasOutputTokens() && src.OutputTokens == 0) {
		dst.OutputTokens = src.OutputTokens
	}
	if src.OutputTokensDetails != nil {
		dst.thinkingTokens = src.OutputTokensDetails.ThinkingTokens
		dst.thinkingTokensPresent = true
	}
}

func normalizeAnthropicPromptTotal(usage *ClaudeUsage, promptTokens int, promptCacheMissTokens *int) {
	if promptTokens > 0 {
		usage.promptTotalTokens = promptTokens
		usage.promptTotalPresent = true
		usage.promptMissLimit = nil
	}
	if promptCacheMissTokens != nil {
		miss := max(*promptCacheMissTokens, 0)
		if !usage.promptTotalPresent {
			usage.InputTokens = miss
			return
		}
		usage.promptMissLimit = &miss
	}
	if usage.promptTotalPresent {
		// A miss may include cache creation. Never bill it again as ordinary
		// input, even when a later stream event supplies the write breakdown.
		usage.InputTokens = max(usage.promptTotalTokens-usage.CacheReadInputTokens-usage.CacheCreationInputTokens, 0)
		if usage.promptMissLimit != nil {
			usage.InputTokens = min(usage.InputTokens, *usage.promptMissLimit)
		}
	}
}

func mergeAnthropicCacheCreationUsage(dst *ClaudeUsage, src apicompat.AnthropicUsage) {
	if src.HasCacheCreationInputTokens() && (src.CacheCreationInputTokens > 0 || dst.CacheCreationInputTokens <= 0) {
		dst.CacheCreationInputTokens = max(src.CacheCreationInputTokens, 0)
		dst.cacheCreationInputTokensPresent = true
		dst.cacheCreationInputTokensFromDetails = false
	}
	if src.CacheCreation != nil {
		if src.CacheCreation.Ephemeral5mInputTokens != nil {
			dst.CacheCreation5mTokens = max(*src.CacheCreation.Ephemeral5mInputTokens, 0)
		}
		if src.CacheCreation.Ephemeral1hInputTokens != nil {
			dst.CacheCreation1hTokens = max(*src.CacheCreation.Ephemeral1hInputTokens, 0)
		}
		if (!dst.cacheCreationInputTokensPresent || dst.cacheCreationInputTokensFromDetails || dst.CacheCreationInputTokens <= 0) && (src.CacheCreation.Ephemeral5mInputTokens != nil || src.CacheCreation.Ephemeral1hInputTokens != nil) {
			dst.CacheCreationInputTokens = dst.CacheCreation5mTokens + dst.CacheCreation1hTokens
			dst.cacheCreationInputTokensFromDetails = true
		}
	}
}

func mergeRawAnthropicCacheCreationUsage(node gjson.Result, dst *ClaudeUsage) {
	aggregate := node.Get("cache_creation_input_tokens")
	usage := apicompat.AnthropicUsage{
		CacheCreationInputTokens:        int(aggregate.Int()),
		CacheCreationInputTokensPresent: aggregate.Exists() && aggregate.Type != gjson.Null,
		CacheCreation:                   &apicompat.AnthropicCacheCreation{},
	}
	if !usage.CacheCreationInputTokensPresent {
		usage.CacheCreationInputTokens = apicompat.CacheWriteAlias(node)
		usage.CacheCreationInputTokensPresent = usage.CacheCreationInputTokens > 0
	}
	if tokens := node.Get("cache_creation.ephemeral_5m_input_tokens"); tokens.Exists() && tokens.Type != gjson.Null {
		value := int(tokens.Int())
		usage.CacheCreation.Ephemeral5mInputTokens = &value
	}
	if tokens := node.Get("cache_creation.ephemeral_1h_input_tokens"); tokens.Exists() && tokens.Type != gjson.Null {
		value := int(tokens.Int())
		usage.CacheCreation.Ephemeral1hInputTokens = &value
	}
	mergeAnthropicCacheCreationUsage(dst, usage)
}

func syncAnthropicResponsesUsage(state *apicompat.AnthropicEventToResponsesState, usage ClaudeUsage) {
	state.InputTokens = usage.InputTokens
	state.OutputTokens = usage.OutputTokens
	state.CacheReadInputTokens = usage.CacheReadInputTokens
	state.CacheCreationInputTokens = usage.CacheCreationInputTokens
	state.Usage = claudeUsageToAnthropicUsage(usage)
}

func normalizeAnthropicEventUsageForResponses(event *apicompat.AnthropicStreamEvent, usage ClaudeUsage) {
	normalize := func(dst *apicompat.AnthropicUsage) {
		if dst == nil {
			return
		}
		dst.InputTokens = usage.InputTokens
		dst.OutputTokens = usage.OutputTokens
		dst.CacheReadInputTokens = usage.CacheReadInputTokens
		dst.CacheCreationInputTokens = usage.CacheCreationInputTokens
		dst.CacheCreationInputTokensPresent = true
		dst.CacheCreation = claudeUsageToAnthropicUsage(usage).CacheCreation
		if usage.thinkingTokensPresent {
			dst.OutputTokensDetails = &apicompat.AnthropicOutputTokensDetails{ThinkingTokens: usage.thinkingTokens}
		}
	}
	normalize(event.Usage)
	if event.Message != nil {
		normalize(&event.Message.Usage)
	}
}

func claudeUsageToAnthropicUsage(usage ClaudeUsage) apicompat.AnthropicUsage {
	out := apicompat.AnthropicUsage{
		InputTokens:              usage.InputTokens,
		OutputTokens:             usage.OutputTokens,
		CacheCreationInputTokens: usage.CacheCreationInputTokens,
		CacheReadInputTokens:     usage.CacheReadInputTokens,
	}
	if usage.CacheCreation5mTokens > 0 || usage.CacheCreation1hTokens > 0 {
		out.CacheCreation = &apicompat.AnthropicCacheCreation{
			Ephemeral5mInputTokens: &usage.CacheCreation5mTokens,
			Ephemeral1hInputTokens: &usage.CacheCreation1hTokens,
		}
	}
	return out
}

// parseAnthropicSSEField parses an SSE field line in the form "field:value" or "field: value".
// According to the SSE spec (https://html.spec.whatwg.org/multipage/server-sent-events.html#event-stream-interpretation),
// the space after the colon is optional. This function handles both formats.
func parseAnthropicSSEField(line, field string) (string, bool) {
	prefix := field + ":"
	if !strings.HasPrefix(line, prefix) {
		return "", false
	}
	return strings.TrimSpace(strings.TrimPrefix(line, prefix)), true
}

// Prefer the raw event's stop_details when the stream reader has marked it.
func markResponsesClaudeRefusal(c *gin.Context, event *apicompat.AnthropicStreamEvent, usage *ClaudeUsage) {
	if (event.Delta == nil || event.Delta.StopReason != "refusal") &&
		(event.Message == nil || apicompat.AnthropicStopReasonString(event.Message.StopReason) != "refusal") {
		return
	}
	if GetOpsCyberPolicy(c) == nil {
		if payload, err := json.Marshal(event); err == nil {
			MarkClaudeRefusalPayload(c, "", payload, usage)
		}
	}
	UpdateOpsCyberPolicyUsage(c, usage.InputTokens+usage.CacheCreationInputTokens+usage.CacheReadInputTokens, usage.OutputTokens)
}

// handleResponsesBufferedStreamingResponse reads all Anthropic SSE events from
// the upstream streaming response, assembles them into a complete Anthropic
// response, converts to Responses API JSON format, and writes it to the client.
func (s *GatewayService) handleResponsesBufferedStreamingResponse(
	resp *http.Response,
	c *gin.Context,
	originalModel string,
	mappedModel string,
	reasoningEffort *string,
	startTime time.Time,
	clientToolMapping apicompat.ResponsesClientToolMapping,
) (*ForwardResult, error) {
	observer := beginUpstreamResponseModelObservation(c)
	requestID := resp.Header.Get("x-request-id")

	// Accumulate the final Anthropic response from streaming events
	var finalResp *apicompat.AnthropicResponse
	var usage ClaudeUsage
	var toolArgs bufferedToolArguments
	disconnected, streamErr := s.consumeResponsesAnthropicStream(c, resp.Body, func(event *apicompat.AnthropicStreamEvent, _ bool) error {
		// message_start carries the initial response structure
		if event.Type == "message_start" && event.Message != nil {
			finalResp = event.Message
			mergeAnthropicUsage(&usage, event.Message.Usage, mappedModel)
		}

		// message_delta carries final usage and stop_reason
		if event.Type == "message_delta" {
			if event.Usage != nil {
				mergeAnthropicUsage(&usage, *event.Usage, mappedModel)
			}
			if event.Delta != nil && event.Delta.StopReason != "" && finalResp != nil {
				finalResp.StopReason = apicompat.AnthropicStopReasonPtr(event.Delta.StopReason)
			}
		}

		markResponsesClaudeRefusal(c, event, &usage)
		// Accumulate content blocks
		if event.Type == "content_block_start" && event.ContentBlock != nil && finalResp != nil {
			finalResp.Content = append(finalResp.Content, *event.ContentBlock)
		}
		if event.Type == "content_block_delta" && event.Delta != nil && finalResp != nil && event.Index != nil {
			idx := *event.Index
			if idx >= 0 && idx < len(finalResp.Content) {
				switch event.Delta.Type {
				case "text_delta":
					finalResp.Content[idx].Text += event.Delta.Text
				case "thinking_delta":
					finalResp.Content[idx].Thinking += event.Delta.Thinking
				case "signature_delta":
					finalResp.Content[idx].Signature += event.Delta.Signature
				case "input_json_delta":
					toolArgs.add(&finalResp.Content[idx].Input, idx, event.Delta.PartialJSON, true)
				}
			}
		}
		return nil
	}, nil)
	if streamErr != nil || disconnected {
		statusCode, code, message := http.StatusBadGateway, "upstream_stream_error", "Upstream stream ended before completion"
		var sseErr *sseStreamErrorEventError
		if errors.As(streamErr, &sseErr) {
			parseSSEUsagePassthrough(sseErr.RawData, &usage, mappedModel)
			if MarkClaudeSafeguardError(c, "", http.StatusOK, []byte(sseErr.RawData), &usage) {
				statusCode, code = http.StatusBadRequest, "invalid_request_error"
				message = firstNonEmpty(sanitizeUpstreamErrorMessage(gjson.Get(sseErr.RawData, "error.message").String()), "Request blocked by upstream safeguards")
			}
		}
		if !disconnected {
			writeResponsesError(c, statusCode, code, message)
		} else if streamErr == nil {
			streamErr = context.Canceled
		}
		MarkOpsStreamError(c, code, message, statusCode)
		if skipDisconnectedBufferedUsage(c, &usage) {
			return nil, streamErr
		}
		return &ForwardResult{
			UpstreamResponseModel:         observer.Model(),
			UpstreamResponseModelConflict: observer.Conflict(),
			UpstreamResponseServiceTier:   observer.ServiceTier(),
			RequestID:                     requestID, UpstreamHeaders: resp.Header, Usage: usage,
			Model: originalModel, UpstreamModel: mappedModel, ReasoningEffort: reasoningEffort,
			Duration: time.Since(startTime), ClientDisconnect: disconnected}, streamErr
	}

	if finalResp == nil {
		writeResponsesError(c, http.StatusBadGateway, "server_error", "Upstream stream ended without a response")
		return nil, fmt.Errorf("upstream stream ended without response")
	}

	// Update usage from accumulated delta
	normalizeAnthropicEventUsageForResponses(&apicompat.AnthropicStreamEvent{Message: finalResp}, usage)

	// Convert to Responses format
	if isClaude55SignedThinkingModel(mappedModel) {
		finalResp.Model = mappedModel
	}
	responsesResp := apicompat.AnthropicToResponsesResponse(finalResp)
	responsesResp.Model = originalModel // Use original model name

	if s.responseHeaderFilter != nil {
		responseheaders.WriteFilteredHeaders(c.Writer.Header(), resp.Header, s.responseHeaderFilter)
	}
	// 非流式响应必须是 application/json。上游被强制流式后会返回
	// Content-Type: text/event-stream，经 WriteFilteredHeaders 透传后会污染
	// 响应头；而 c.Data/c.JSON 走 Gin 的 writeContentType（仅当头不存在时才设置），
	// 无法覆盖已存在的 SSE 头。这里显式 Set 强制改回 JSON，避免下游中间层
	// （如 new-api）按 Content-Type 误判为流式。
	c.Writer.Header().Set("Content-Type", "application/json; charset=utf-8")
	if respBytes, err := json.Marshal(responsesResp); err == nil {
		respBytes = reverseToolNamesIfPresent(c, respBytes)
		respBytes, _, err = apicompat.RestoreResponsesClientToolPayload(respBytes, clientToolMapping)
		if err != nil {
			return nil, fmt.Errorf("restore responses client tools: %w", err)
		}
		c.Data(http.StatusOK, "application/json; charset=utf-8", respBytes)
	} else {
		c.JSON(http.StatusOK, responsesResp)
	}

	return &ForwardResult{
		UpstreamResponseModel:         observer.Model(),
		UpstreamResponseModelConflict: observer.Conflict(),
		UpstreamResponseServiceTier:   observer.ServiceTier(),
		RequestID:                     requestID,
		UpstreamHeaders:               resp.Header,
		Usage:                         usage,
		Model:                         originalModel,
		UpstreamModel:                 mappedModel,
		ReasoningEffort:               reasoningEffort,
		Stream:                        false,
		Duration:                      time.Since(startTime),
	}, nil
}

// handleResponsesStreamingResponse reads Anthropic SSE events from upstream,
// converts each to Responses SSE events, and writes them to the client.
func (s *GatewayService) handleResponsesStreamingResponse(
	resp *http.Response,
	c *gin.Context,
	originalModel string,
	mappedModel string,
	reasoningEffort *string,
	startTime time.Time,
	clientToolMapping apicompat.ResponsesClientToolMapping,
) (*ForwardResult, error) {
	observer := beginUpstreamResponseModelObservation(c)
	requestID := resp.Header.Get("x-request-id")

	if s.responseHeaderFilter != nil {
		responseheaders.WriteFilteredHeaders(c.Writer.Header(), resp.Header, s.responseHeaderFilter)
	}
	c.Writer.Header().Set("Content-Type", "text/event-stream")
	c.Writer.Header().Set("Cache-Control", "no-cache")
	c.Writer.Header().Set("Connection", "keep-alive")
	c.Writer.Header().Set("X-Accel-Buffering", "no")
	c.Writer.WriteHeader(http.StatusOK)

	state := apicompat.NewAnthropicEventToResponsesState()
	state.Model = originalModel
	state.PreserveThinkingSignatures = isClaude55SignedThinkingModel(mappedModel)
	clientToolRestorer := apicompat.NewResponsesClientToolStreamRestorer(clientToolMapping)
	var usage ClaudeUsage
	visible := streamFirstOutput{start: startTime}
	var clientDisconnected, complete bool
	writerSizeBeforeStream := c.Writer.Size()

	resultWithUsage := func() *ForwardResult {
		first := visible.ms
		if !complete || clientDisconnected {
			first = nil // Partial usage and drain time cannot measure delivered TPS.
		}
		return &ForwardResult{
			UpstreamResponseModel:         observer.Model(),
			UpstreamResponseModelConflict: observer.Conflict(),
			UpstreamResponseServiceTier:   observer.ServiceTier(),
			RequestID:                     requestID,
			UpstreamHeaders:               resp.Header,
			Usage:                         usage,
			Model:                         originalModel,
			UpstreamModel:                 mappedModel,
			ReasoningEffort:               reasoningEffort,
			Stream:                        true,
			Duration:                      time.Since(startTime),
			FirstTokenMs:                  first,
			ClientDisconnect:              clientDisconnected,
		}
	}

	// processEvent handles a single parsed Anthropic SSE event.
	processEvent := func(event *apicompat.AnthropicStreamEvent, disconnected bool) error {
		RecordOpsSlowAnthropicEvent(c, event)
		// Extract usage from message_delta
		if event.Type == "message_delta" && event.Usage != nil {
			mergeAnthropicUsage(&usage, *event.Usage, mappedModel)
			recordInflightTokens(c, usage.InputTokens, usage.OutputTokens)
		}
		// Also capture usage from message_start
		if event.Type == "message_start" && event.Message != nil {
			mergeAnthropicUsage(&usage, event.Message.Usage, mappedModel)
			recordInflightTokens(c, usage.InputTokens, usage.OutputTokens)
		}

		markResponsesClaudeRefusal(c, event, &usage)
		// Keep the terminal Responses usage aligned with the normalized billing
		// buckets. Normalize the converter input too, so message handlers cannot
		// restore the provider's overlapping raw input total.
		syncAnthropicResponsesUsage(state, usage)
		normalizeAnthropicEventUsageForResponses(event, usage)

		// Convert to Responses events
		events := apicompat.AnthropicEventToResponsesEvents(event, state)
		if disconnected {
			return nil
		}
		for _, evt := range events {
			payload, err := json.Marshal(evt)
			if err != nil {
				logger.L().Warn("forward_as_responses stream: failed to marshal event",
					zap.Error(err),
					zap.String("request_id", requestID),
				)
				return fmt.Errorf("marshal responses event: %w", err)
			}
			payload = reverseToolNamesIfPresent(c, payload)
			payloads, _, err := clientToolRestorer.RestoreEvent(payload)
			if err != nil {
				logger.L().Warn("forward_as_responses stream: failed to restore client tools",
					zap.Error(err),
					zap.String("request_id", requestID),
				)
				return fmt.Errorf("restore responses event: %w", err)
			}
			for _, restored := range payloads {
				eventType := gjson.GetBytes(restored, "type").String()
				if _, err := fmt.Fprintf(c.Writer, "event: %s\ndata: %s\n\n", eventType, restored); err != nil {
					logger.L().Info("forward_as_responses stream: client disconnected",
						zap.String("request_id", requestID),
					)
					return errResponsesClientDisconnected
				}
				visible.responses(restored, eventType)
			}
		}
		if len(events) > 0 {
			if err := flushResponsesWriter(c); err != nil {
				return errResponsesClientDisconnected
			}
			visible.flushed(c)
		}
		return nil
	}
	var streamErr error
	clientDisconnected, streamErr = s.consumeResponsesAnthropicStream(c, resp.Body, processEvent, func() error {
		// Codex's idle timer observes SSE events, not comment-only heartbeats.
		_, err := fmt.Fprint(c.Writer, "event: ping\ndata: {\"type\":\"ping\"}\n\n")
		if err == nil {
			return flushResponsesWriter(c)
		}
		return err
	})
	complete = streamErr == nil
	var sseErr *sseStreamErrorEventError
	if errors.As(streamErr, &sseErr) {
		parseSSEUsagePassthrough(sseErr.RawData, &usage, mappedModel)
		if clientDisconnected {
			// Connected errors reach ForwardAsResponses with the account platform.
			MarkClaudeSafeguardError(c, "", http.StatusOK, []byte(sseErr.RawData), &usage)
			return resultWithUsage(), context.Canceled
		}
		failure := &anthropicCompatStreamFailure{
			err:     streamErr,
			errType: firstNonEmpty(gjson.Get(sseErr.RawData, "error.type").String(), "upstream_error"),
			message: firstNonEmpty(sanitizeUpstreamErrorMessage(gjson.Get(sseErr.RawData, "error.message").String()), "upstream stream error"),
		}
		return finishAnthropicCompatStreamFailure(c, writerSizeBeforeStream, failure, resultWithUsage(), func() {
			writeAnthropicCompatResponsesStreamFailure(c, state, clientToolRestorer, failure)
		})
	}
	if streamErr != nil || clientDisconnected {
		markResponsesStreamFailure(c, state, clientToolRestorer, clientDisconnected, streamErr)
		logger.L().Warn("forward_as_responses stream ended abnormally", zap.String("request_id", requestID),
			zap.Bool("client_disconnected", clientDisconnected), zap.Bool("usage_complete", complete), zap.Error(streamErr))
	}
	if clientDisconnected {
		return resultWithUsage(), context.Canceled
	}
	if streamErr != nil && !usage.hasObservedTokens() {
		return nil, streamErr
	}
	return resultWithUsage(), streamErr
}

// A placeholder belongs to content_block_start, never to accumulated fragments.
// Keep the common single-tool response allocation-free for index tracking.
type bufferedToolArguments struct {
	firstPlusOne int
	others       map[int]struct{}
}

func (a *bufferedToolArguments) add(dst *json.RawMessage, index int, fragment string, replaceInitial bool) {
	if fragment == "" {
		return
	}
	first := false
	switch {
	case a.firstPlusOne == 0:
		a.firstPlusOne, first = index+1, true
	case a.firstPlusOne != index+1:
		if _, seen := a.others[index]; !seen {
			if a.others == nil {
				a.others = make(map[int]struct{})
			}
			a.others[index], first = struct{}{}, true
		}
	}
	if first {
		if replaceInitial {
			*dst = (*dst)[:0]
		}
		*dst = appendRawJSON(*dst, fragment)
		return
	}
	*dst = append(*dst, fragment...)
}

// appendRawJSON handles only the initial provider-supplied input.
func appendRawJSON(existing json.RawMessage, fragment string) json.RawMessage {
	// Anthropic initializes tool_use.input to {} in content_block_start, then
	// streams the actual input through input_json_delta events. Treat that empty
	// object as a placeholder instead of prefixing it to the streamed JSON.
	trimmed := bytes.Trim(existing, " \t\r\n")
	if len(trimmed) >= 2 && trimmed[0] == '{' && trimmed[len(trimmed)-1] == '}' &&
		len(bytes.Trim(trimmed[1:len(trimmed)-1], " \t\r\n")) == 0 {
		existing = existing[:0]
	}
	return append(existing, fragment...)
}

// writeResponsesError writes an error response in OpenAI Responses API format.
// When a slot-wait keepalive has already committed HTTP 200 text/event-stream
// headers, emit a protocol-compliant response.failed SSE frame.
func writeResponsesError(c *gin.Context, statusCode int, code, message string) {
	MarkResponseCommitted(c)
	if gatewaySSEStarted(c) {
		writePreOutputResponsesFailedSSE(c, statusCode, code, message)
		return
	}
	c.JSON(statusCode, gin.H{
		"error": gin.H{
			"code":    code,
			"message": message,
		},
	})
}

// mapUpstreamStatusCode maps upstream HTTP status codes to appropriate client-facing codes.
func mapUpstreamStatusCode(code int) int {
	if code >= 500 {
		return http.StatusBadGateway
	}
	return code
}

// mapCompatClientError maps a non-failover upstream error to the client-facing
// status and message for the Chat Completions and Responses compatibility
// entrypoints.
//
// Statuses that describe the caller's own request (400/404/413/422) keep their
// status and sanitized upstream message. Every other status - notably 410 Gone
// from a migrated upstream base URL - is an account/upstream-level condition:
// it is collapsed into a generic 502 so these entrypoints match /v1/messages
// and do not expose upstream migration hints.
func mapCompatClientError(statusCode int, upstreamMessage string) (int, string) {
	switch statusCode {
	case http.StatusBadRequest, http.StatusNotFound,
		http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity:
		return statusCode, upstreamMessage
	default:
		return http.StatusBadGateway, "Upstream request failed"
	}
}
