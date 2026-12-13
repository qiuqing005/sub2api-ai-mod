package service

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/Wei-Shaw/sub2api/internal/pkg/googleapi"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

func (a *Account) usesGeminiGenerationBridge() bool {
	if a == nil || a.Platform != PlatformGemini || a.Type != AccountTypeAPIKey {
		return false
	}
	switch strings.TrimSpace(a.GetCredential("api_protocol")) {
	case APIProtocolResponses, APIProtocolChatCompletions:
		return true
	default:
		return false
	}
}

func (s *GeminiMessagesCompatService) forwardGeminiNativeViaOpenAICompat(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	originalModel string,
	action string,
	stream bool,
	body []byte,
) (*ForwardResult, error) {
	start := time.Now()
	if s == nil || s.httpUpstream == nil {
		return nil, s.writeGoogleError(c, http.StatusBadGateway, "OpenAI-compatible Gemini upstream is not configured")
	}
	apiKey := strings.TrimSpace(account.GetCredential("api_key"))
	if apiKey == "" {
		return nil, s.writeGoogleError(c, http.StatusBadGateway, "gemini api_key not configured")
	}
	protocol := APIProtocolChatCompletions
	if strings.TrimSpace(account.GetCredential("api_protocol")) == APIProtocolResponses {
		protocol = APIProtocolResponses
	}
	baseURL := ""
	if urls, ok := account.Credentials["api_base_urls"].(map[string]any); ok {
		baseURL, _ = urls[protocol].(string)
		baseURL = strings.TrimSpace(baseURL)
	}
	if baseURL == "" {
		baseURL = strings.TrimSpace(account.GetCredential("base_url"))
	}
	if baseURL == "" {
		return nil, s.writeGoogleError(c, http.StatusBadGateway, "OpenAI-compatible Gemini base_url is not configured")
	}
	if s.cfg == nil {
		return nil, s.writeGoogleError(c, http.StatusServiceUnavailable, "Gemini gateway configuration unavailable")
	}
	baseURL, err := s.validateUpstreamBaseURL(baseURL)
	if err != nil {
		return nil, s.writeGoogleError(c, http.StatusBadGateway, "Invalid Gemini upstream base URL")
	}
	mappedModel := account.GetMappedModel(originalModel)
	if action == "countTokens" {
		return s.writeGeminiCountTokensFromBody(c, mappedModel, body)
	}

	chatBody, err := geminiNativeRequestToChatCompletions(mappedModel, body, stream)
	if err != nil {
		return nil, s.writeGoogleError(c, http.StatusBadRequest, err.Error())
	}
	endpoint := "/v1/chat/completions"
	if protocol == APIProtocolResponses {
		if gjson.GetBytes(chatBody, "stop").Exists() {
			return nil, s.writeGoogleError(c, http.StatusBadRequest, "stopSequences requires Chat Completions or native Gemini")
		}
		var chatRequest apicompat.ChatCompletionsRequest
		if err := json.Unmarshal(chatBody, &chatRequest); err != nil {
			return nil, s.writeGoogleError(c, http.StatusBadRequest, "Invalid Gemini request")
		}
		request, err := apicompat.ChatCompletionsToResponses(&chatRequest)
		if err != nil {
			return nil, s.writeGoogleError(c, http.StatusBadRequest, "Invalid Gemini request")
		}
		// The shared converter defaults to Codex streaming and a minimum budget.
		// Gemini relays support the requested mode and exact generation limit.
		request.Stream = stream
		request.MaxOutputTokens = chatRequest.MaxTokens
		request.Include = nil
		chatBody, err = json.Marshal(request)
		if err != nil {
			return nil, err
		}
		endpoint = "/v1/responses"
	}
	SetActualOpenAIUpstreamEndpoint(c, endpoint)
	fullURL := buildOpenAIEndpointURL(baseURL, endpoint)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, fullURL, bytes.NewReader(chatBody))
	if err != nil {
		return nil, s.writeGoogleError(c, http.StatusBadGateway, err.Error())
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+apiKey)
	if stream {
		req.Header.Set("Accept", "text/event-stream")
	}

	proxyURL := ""
	if account.ProxyID != nil && account.Proxy != nil {
		proxyURL = account.Proxy.URL()
	}
	resp, err := observeHTTPUpstream(c, s.httpUpstream).Do(req, proxyURL, account.ID, account.Concurrency)
	if err != nil {
		return nil, s.handleUpstreamTransportError(ctx, c, account, err)
	}
	closeBody := sync.OnceFunc(func() { _ = resp.Body.Close() })
	defer closeBody()
	if resp.StatusCode >= 400 {
		errBody := s.readUpstreamErrorBody(resp)
		requestID := resp.Header.Get("x-request-id")
		policy := ErrorPolicyNone
		if s.rateLimitService != nil {
			policy = s.rateLimitService.CheckErrorPolicy(ctx, account, resp.StatusCode, errBody, mappedModel)
		}
		if policy == ErrorPolicyNone && s.rateLimitService != nil {
			s.handleGeminiUpstreamError(ctx, account, resp.StatusCode, resp.Header, errBody)
		}
		if policy == ErrorPolicyMatched || policy == ErrorPolicyTempUnscheduled {
			s.recordGeminiNativeUpstreamError(c, account, resp.StatusCode, errBody, requestID)
			return nil, &UpstreamFailoverError{StatusCode: resp.StatusCode, ResponseBody: errBody}
		}
		if failover := s.skippedErrorPolicyFailoverError(c, account, resp.StatusCode, errBody, requestID); failover != nil {
			return nil, failover
		}
		if policy == ErrorPolicySkipped && account.IsCustomErrorCodesEnabled() {
			return nil, s.writeGeminiCustomCodeSkippedError(c, account, resp.StatusCode, requestID, errBody, func() {
				_ = s.writeGoogleError(c, http.StatusInternalServerError, geminiCustomCodeSkippedClientMessage)
			})
		}
		s.recordGeminiNativeUpstreamError(c, account, resp.StatusCode, errBody, requestID)
		return nil, s.writeGoogleError(c, resp.StatusCode, sanitizeUpstreamErrorMessage(extractGeminiBridgeErrorMessage(errBody)))
	}

	if stream {
		// Close a blocked read on cancellation, including custom upstream transports.
		stopClosing := context.AfterFunc(ctx, closeBody)
		defer stopClosing()
		result, err := s.pipeOpenAIStreamAsGemini(ctx, c, resp.Body, mappedModel, protocol, start)
		result.RequestID = resp.Header.Get("x-request-id")
		if result.HasFailedDeliveryReceipt() && strings.TrimSpace(result.RequestID) == "" {
			result.RequestID = "gemini-failed:" + generateRequestID()
		}
		result.Model = originalModel
		result.UpstreamHeaders = resp.Header
		result.Duration = time.Since(start)
		return result, err
	}
	raw, err := readUpstreamResponseBodyLimited(resp.Body, resolveUpstreamResponseReadLimit(s.cfg))
	if err != nil || !json.Valid(raw) {
		return nil, s.writeGoogleError(c, http.StatusBadGateway, "Invalid Gemini upstream response")
	}
	usage, _ := extractOpenAIUsageFromJSONBytes(raw)
	result := &ForwardResult{
		RequestID: resp.Header.Get("x-request-id"), UpstreamHeaders: resp.Header,
		Model: originalModel, UpstreamModel: mappedModel, Usage: geminiBridgeClaudeUsage(usage),
		Duration: time.Since(start),
	}
	if status, explicit := geminiBridgeFailureStatus(raw, "", gjson.ParseBytes(raw), false); status != 0 {
		if explicit {
			result.failedDelivery = &failedDeliveryReceipt{}
			if strings.TrimSpace(result.RequestID) == "" {
				result.RequestID = "gemini-failed:" + generateRequestID()
			}
		}
		return result, s.writeGoogleError(c, status, sanitizeUpstreamErrorMessage(extractGeminiBridgeErrorMessage(raw)))
	}
	rawUsage := geminiBridgeUsageObject(raw)
	if !rawUsage.IsObject() {
		return result, s.writeGoogleError(c, http.StatusBadGateway, "Gemini upstream response omitted usage")
	}
	usageMetadata := geminiBridgeUsageMetadata(usage, rawUsage)
	if protocol == APIProtocolResponses {
		var response apicompat.ResponsesResponse
		responseBody := raw
		if root := gjson.ParseBytes(raw); root.Get("error").Type == gjson.String && geminiBridgeJSONHasAnswer(root) {
			// Relay notes are not Responses errors and may have a different JSON type.
			responseBody, _ = sjson.DeleteBytes(raw, "error")
		}
		if err := json.Unmarshal(responseBody, &response); err != nil || (response.Status != "completed" && response.Status != "incomplete") {
			return nil, s.writeGoogleError(c, http.StatusBadGateway, "Invalid Gemini upstream response")
		}
		raw, err = json.Marshal(apicompat.ResponsesToChatCompletions(&response, mappedModel))
		if err != nil {
			return nil, err
		}
	}
	if !gjson.GetBytes(raw, "choices").IsArray() || len(gjson.GetBytes(raw, "choices").Array()) == 0 {
		return nil, s.writeGoogleError(c, http.StatusBadGateway, "Empty Gemini upstream response")
	}
	message := gjson.GetBytes(raw, "choices.0.message")
	parts, err := geminiBridgeBufferedParts(message)
	if err != nil {
		return result, s.writeGoogleError(c, http.StatusBadGateway, err.Error())
	}
	finish := geminiBridgeFinishReason(gjson.GetBytes(raw, "choices.0.finish_reason").String())
	if len(parts) == 0 && finish == "STOP" {
		return result, s.writeGoogleError(c, http.StatusBadGateway, "Empty Gemini upstream answer")
	}
	geminiBody := geminiBridgePartsPayload(parts, mappedModel, finish, usageMetadata)
	c.Data(http.StatusOK, "application/json", geminiBody)
	return result, nil
}

func (s *GeminiMessagesCompatService) writeGeminiCountTokensFromBody(c *gin.Context, model string, body []byte) (*ForwardResult, error) {
	count := estimateGeminiCountTokens(body)
	payload, _ := json.Marshal(map[string]any{
		"totalTokens": count,
		"model":       model,
	})
	c.Data(http.StatusOK, "application/json", payload)
	return &ForwardResult{Model: model, UpstreamModel: model}, nil
}

func geminiNativeRequestToChatCompletions(model string, body []byte, stream bool) ([]byte, error) {
	msgs, err := geminiBridgeMessages(body)
	if err != nil {
		return nil, err
	}
	functions, err := geminiBridgeFunctions(body)
	if err != nil {
		return nil, err
	}
	out := map[string]any{
		"model":    model,
		"messages": msgs,
		"stream":   stream,
	}
	for key := range gjson.ParseBytes(body).Map() {
		switch key {
		case "contents", "systemInstruction", "generationConfig", "tools", "toolConfig":
		default:
			return nil, fmt.Errorf("Gemini field %q requires a native Gemini upstream", key)
		}
	}
	for key, opt := range gjson.GetBytes(body, "generationConfig").Map() {
		switch key {
		case "temperature", "maxOutputTokens":
		case "topP":
			out["top_p"] = opt.Value()
		case "stopSequences":
			out["stop"] = opt.Value()
		case "candidateCount":
			if opt.Int() != 1 {
				return nil, errors.New("multiple candidates require a native Gemini upstream")
			}
		default:
			return nil, fmt.Errorf("generationConfig.%s requires a native Gemini upstream", key)
		}
	}
	if len(functions) > 0 {
		out["tools"] = functions
	}
	if conf := gjson.GetBytes(body, "toolConfig.functionCallingConfig"); conf.Exists() {
		switch strings.ToUpper(conf.Get("mode").String()) {
		case "", "AUTO":
			out["tool_choice"] = "auto"
		case "NONE":
			out["tool_choice"] = "none"
		case "ANY":
			out["tool_choice"] = "required"
		default:
			return nil, errors.New("unsupported function calling mode")
		}
		if names := conf.Get("allowedFunctionNames"); len(names.Array()) > 0 {
			allowed := map[string]bool{}
			for _, name := range names.Array() {
				allowed[name.String()] = true
			}
			var subset []map[string]any
			for _, f := range functions {
				if allowed[f["function"].(map[string]any)["name"].(string)] {
					subset = append(subset, f)
				}
			}
			if len(subset) != len(allowed) {
				return nil, errors.New("allowed function not declared")
			}
			out["tools"] = subset
		}
	}
	if stream {
		out["stream_options"] = map[string]bool{"include_usage": true}
	}
	if temp := gjson.GetBytes(body, "generationConfig.temperature"); temp.Exists() {
		out["temperature"] = temp.Value()
	}
	if maxTok := gjson.GetBytes(body, "generationConfig.maxOutputTokens"); maxTok.Exists() {
		out["max_tokens"] = maxTok.Value()
	}
	return json.Marshal(out)
}

func geminiBridgeClaudeUsage(usage OpenAIUsage) ClaudeUsage {
	return ClaudeUsage{
		InputTokens:  max(usage.InputTokens-usage.CacheReadInputTokens-usage.CacheCreationInputTokens, 0),
		OutputTokens: usage.OutputTokens, CacheReadInputTokens: usage.CacheReadInputTokens,
		CacheCreationInputTokens: usage.CacheCreationInputTokens, ImageOutputTokens: usage.ImageOutputTokens,
	}
}

func geminiBridgeUsageObject(raw []byte) gjson.Result {
	if usage := gjson.GetBytes(raw, "response.usage"); usage.IsObject() {
		return usage
	}
	return gjson.GetBytes(raw, "usage")
}

func geminiBridgeUsageMetadata(usage OpenAIUsage, raw gjson.Result) map[string]any {
	thoughts := max(int(firstPositiveGJSONInt(raw.Get("completion_tokens_details.reasoning_tokens"), raw.Get("output_tokens_details.reasoning_tokens"))), 0)
	metadata := map[string]any{
		"promptTokenCount":        usage.InputTokens,
		"candidatesTokenCount":    max(usage.OutputTokens-thoughts, 0),
		"totalTokenCount":         usage.InputTokens + usage.OutputTokens,
		"cachedContentTokenCount": usage.CacheReadInputTokens,
	}
	if thoughts > 0 {
		metadata["thoughtsTokenCount"] = thoughts
	}
	return metadata
}

func geminiBridgeFinishReason(finish string) string {
	switch finish {
	case "length":
		return "MAX_TOKENS"
	case "content_filter":
		return "SAFETY"
	default:
		return "STOP"
	}
}

func geminiBridgePartsPayload(parts []geminiBridgePart, model, finish string, metadata map[string]any) []byte {
	if parts == nil {
		parts = []geminiBridgePart{}
	}
	candidate := map[string]any{
		"content": map[string]any{"role": "model", "parts": parts},
	}
	if finish != "" {
		candidate["finishReason"] = finish
	}
	payload := map[string]any{
		"candidates": []map[string]any{
			candidate,
		},
		"modelVersion": model,
	}
	if metadata != nil {
		payload["usageMetadata"] = metadata
	}
	data, _ := json.Marshal(payload)
	return data
}

func (s *GeminiMessagesCompatService) pipeOpenAIStreamAsGemini(ctx context.Context, c *gin.Context, body io.Reader, model, protocol string, start time.Time) (*ForwardResult, error) {
	result := &ForwardResult{Model: model, UpstreamModel: model, Stream: true}
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	var parser openAICompatSSEFrameParser
	state := apicompat.NewResponsesEventToChatState()
	state.Model = model
	var metadata map[string]any
	var streamErr error
	var queue geminiBridgeQueue
	var receipt failedDeliveryReceipt
	var tail deliveryTail
	var exactText string
	var exactTokens int
	var explicitFailure, skippedChoices bool
	var finalVisibleLimit *int
	var sentParts int
	var sentVisibleParts int
	var sawThought bool
	streamStatus := http.StatusBadGateway
	streamMessage := "Gemini upstream stream did not complete"
	finish := ""
	terminal := false
	write := func(data []byte) error {
		if result.ClientDisconnect {
			return io.ErrClosedPipe
		}
		if err := ctx.Err(); err != nil {
			result.ClientDisconnect = true
			return err
		}
		if !c.Writer.Written() {
			c.Header("Content-Type", "text/event-stream")
			c.Header("Cache-Control", "no-cache")
			c.Status(http.StatusOK)
		}
		MarkResponseCommitted(c)
		n, err := fmt.Fprintf(c.Writer, "data: %s\n\n", data)
		if err == nil && n != len(data)+8 {
			err = io.ErrShortWrite
		}
		if err != nil {
			result.ClientDisconnect = true
			return err
		}
		if err := flushResponsesWriter(c); err != nil {
			result.ClientDisconnect = true
			return err
		}
		return ctx.Err()
	}
	emitPart := func(p geminiBridgePart) error {
		if err := write(geminiBridgePartsPayload([]geminiBridgePart{p}, model, "", nil)); err != nil {
			return err
		}
		sentParts++
		if p.Thought {
			sawThought = true
		} else if p.Text != "" || p.Call != nil {
			sentVisibleParts++
			if exactTokens > 0 && exactText == p.Text {
				receipt.outputTokens += min(exactTokens, math.MaxInt-receipt.outputTokens)
				exactTokens = 0
			} else {
				tail.append(p.Text)
			}
			if p.Call != nil {
				tail.append(p.Call.Name)
				tail.append(string(p.Call.Args))
			}
		}
		if result.FirstTokenMs == nil {
			ms := int(time.Since(start).Milliseconds())
			result.FirstTokenMs = &ms
			RecordOpsFirstVisibleOutput(c, int64(ms))
		}
		return nil
	}
	consume := func(frame openAICompatSSEFrame, ok bool) {
		if !ok || terminal || result.ClientDisconnect || ctx.Err() != nil {
			return
		}
		raw := []byte(frame.Data)
		if strings.TrimSpace(frame.Data) == "[DONE]" {
			if protocol == APIProtocolChatCompletions && finish != "" {
				terminal = true
			}
			if !terminal {
				terminal, streamErr = true, io.ErrUnexpectedEOF
			}
			return
		}
		if !json.Valid(raw) {
			streamErr = errors.New("invalid Gemini upstream stream event")
			terminal = true
			return
		}
		kind := effectiveOpenAISSEEventType(raw, frame.EventType)
		rawUsage := geminiBridgeUsageObject(raw)
		usage, hasUsage := openAIUsageFromGJSON(rawUsage)
		if hasUsage {
			next := geminiBridgeClaudeUsage(usage)
			// Sparse usage frames can omit either counter. Absence is not zero.
			if !rawUsage.Get("completion_tokens").Exists() && !rawUsage.Get("output_tokens").Exists() {
				next.OutputTokens = result.Usage.OutputTokens
			}
			if !rawUsage.Get("prompt_tokens").Exists() && !rawUsage.Get("input_tokens").Exists() {
				next.InputTokens = result.Usage.InputTokens
				next.CacheReadInputTokens = result.Usage.CacheReadInputTokens
				next.CacheCreationInputTokens = result.Usage.CacheCreationInputTokens
			}
			result.Usage = next
			metadata = geminiBridgeUsageMetadata(usage, rawUsage)
			recordInflightTokens(c, usage.InputTokens, usage.OutputTokens)
		}
		failureEventType := kind
		if frame.EventType == "error" || frame.EventType == "response.failed" {
			// A payload type must not hide an explicit SSE error event.
			failureEventType = frame.EventType
		}
		if status, explicit := geminiBridgeFailureStatus(raw, failureEventType, gjson.ParseBytes(raw), true); status != 0 {
			streamStatus = status
			explicitFailure = explicit
			if hasUsage && (rawUsage.Get("completion_tokens").Type == gjson.Number || rawUsage.Get("output_tokens").Type == gjson.Number) {
				visible := geminiBridgeVisibleTokens(rawUsage, usage)
				finalVisibleLimit = &visible
			} else {
				finalVisibleLimit = nil
			}
			streamErr = fmt.Errorf("gemini upstream stream failed: %s", failureEventType)
			// Error preludes in either protocol may be followed by a successful finish.
			// Keep the pending failure until that finish or EOF; never turn [DONE] alone into success.
			terminal = result.FirstTokenMs != nil || (failureEventType != "error" && failureEventType != "") ||
				gjson.GetBytes(raw, "choices.0.finish_reason").String() == "error" ||
				gjson.GetBytes(raw, "response.status").String() == "failed" || gjson.GetBytes(raw, "status").String() == "failed"
			return
		}
		// A pending provider prelude must not discard later answer deltas.
		var chunks []apicompat.ChatCompletionsChunk
		before := sentParts
		visibleBefore := sentVisibleParts
		successfulChatFinish := false
		if protocol == APIProtocolResponses {
			var event apicompat.ResponsesStreamEvent
			if err := json.Unmarshal(raw, &event); err != nil {
				streamErr = err
				terminal = true
				return
			}
			event.Type = kind
			chunks = apicompat.ResponsesEventToChatChunks(&event, state)
			terminal = isOpenAICompatResponsesTerminalEvent(event.Type)
		} else {
			var chunk apicompat.ChatCompletionsChunk
			if err := json.Unmarshal(raw, &chunk); err != nil {
				streamErr = err
				terminal = true
				return
			}
			exactText, exactTokens = "", 0
			if len(chunk.Choices) == 1 && chunk.Choices[0].Index == 0 && chunk.Choices[0].Delta.Content != nil && len(queue.parts) == 0 {
				exactText = *chunk.Choices[0].Delta.Content
				exactTokens = geminiDeliveredLogprobs(raw, exactText)
			}
			chunks = []apicompat.ChatCompletionsChunk{chunk}
		}
		for _, chunk := range chunks {
			for _, choice := range chunk.Choices {
				if choice.Index != 0 {
					skippedChoices = true
					continue
				}
				if err := queue.accept(choice.Delta, emitPart); err != nil {
					terminal, streamErr = true, err
					return
				}
				if choice.FinishReason != nil && *choice.FinishReason != "" {
					if err := queue.finish(emitPart); err != nil {
						terminal, streamErr = true, err
						return
					}
					finish = geminiBridgeFinishReason(*choice.FinishReason)
					successfulChatFinish = true
				}
			}
		}
		// Only a cumulative usage snapshot carried by a successfully emitted
		// content delta can advance the receipt. A failure, buffered call, or
		// unrelated final usage event is not evidence that its output arrived.
		hasReasoningCounter := rawUsage.Get("completion_tokens_details.reasoning_tokens").Type == gjson.Number ||
			rawUsage.Get("output_tokens_details.reasoning_tokens").Type == gjson.Number
		if hasUsage && sentVisibleParts > visibleBefore && (!sawThought || hasReasoningCounter) && len(queue.parts) == 0 && !skippedChoices &&
			(rawUsage.Get("completion_tokens").Type == gjson.Number || rawUsage.Get("output_tokens").Type == gjson.Number) {
			receipt.outputTokens = geminiBridgeVisibleTokens(rawUsage, usage)
			tail = deliveryTail{}
		}
		if sentParts > before {
			// An earlier recoverable prelude is not the cause of a later socket
			// close or protocol error after the provider resumed output.
			explicitFailure = false
		}
		if streamErr != nil && result.FirstTokenMs != nil && (kind == "response.completed" || kind == "response.done" ||
			(protocol == APIProtocolChatCompletions && successfulChatFinish)) {
			// A successful terminal supersedes a preceding provider error.
			streamErr = nil
			explicitFailure = false
		}
	}
	frameBytes := 0
	for !terminal && !result.ClientDisconnect && ctx.Err() == nil && scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			frameBytes = 0
		} else {
			frameBytes += len(line) + 1
		}
		if frameBytes > geminiBridgePendingBytes {
			terminal, streamErr = true, errors.New("Gemini upstream SSE frame exceeds bridge limit")
			break
		}
		consume(parser.AddLine(line))
	}
	consume(parser.Finish())
	if streamErr == nil {
		streamErr = scanner.Err()
	}
	if ctx.Err() != nil {
		result.ClientDisconnect = true
		streamErr = ctx.Err()
	}
	if streamErr == nil && !terminal {
		streamErr = io.ErrUnexpectedEOF
	}
	if streamErr == nil && metadata == nil {
		streamErr = errors.New("gemini upstream stream omitted usage")
	}
	if streamErr == nil && (len(queue.parts) > 0 || (result.FirstTokenMs == nil && finish != "MAX_TOKENS" && finish != "SAFETY")) {
		streamErr = errors.New("empty or incomplete Gemini upstream answer")
	}
	if streamErr != nil {
		if result.ClientDisconnect {
			return result, streamErr
		}
		if explicitFailure {
			receipt.localTokens = tail.count(model)
			receipt.outputTokens += min(receipt.localTokens, math.MaxInt-receipt.outputTokens)
			if finalVisibleLimit != nil {
				receipt.outputTokens = min(receipt.outputTokens, *finalVisibleLimit)
			}
			result.failedDelivery = &receipt
		}
		MarkOpsStreamError(c, "upstream_stream_error", streamMessage, streamStatus)
		if !c.Writer.Written() {
			s.writeGoogleError(c, streamStatus, streamMessage)
			return result, streamErr
		}
		payload, _ := json.Marshal(map[string]any{"error": map[string]any{
			"code": streamStatus, "status": googleapi.HTTPStatusToGoogleStatus(streamStatus), "message": streamMessage,
		}, "usageMetadata": metadata})
		_ = write(payload)
		return result, streamErr
	}
	return result, write(geminiBridgePartsPayload(nil, model, finish, metadata))
}

func geminiBridgeVisibleTokens(raw gjson.Result, usage OpenAIUsage) int {
	hidden := max(0, firstPositiveGJSONInt(raw.Get("completion_tokens_details.reasoning_tokens"), raw.Get("output_tokens_details.reasoning_tokens")))
	visible := max(0, usage.OutputTokens) - min(max(0, usage.OutputTokens), hidden)
	return max(0, visible-max(0, usage.ImageOutputTokens))
}

func geminiDeliveredLogprobs(raw []byte, text string) int {
	probs := gjson.GetBytes(raw, "choices.0.logprobs.content")
	if text == "" || !probs.IsArray() {
		return 0
	}
	n := 0
	valid := true
	probs.ForEach(func(_, entry gjson.Result) bool {
		token := entry.Get("token")
		if token.Type != gjson.String || token.Str == "" || !strings.HasPrefix(text, token.Str) {
			valid = false
			return false
		}
		text = text[len(token.Str):]
		n++
		return true
	})
	if !valid || text != "" {
		return 0
	}
	return n
}

func extractGeminiBridgeErrorMessage(raw []byte) string {
	for _, path := range []string{"response.error.message", "error.message", "message"} {
		if message := gjson.GetBytes(raw, path).String(); message != "" {
			return message
		}
	}
	return "Gemini upstream request failed"
}

func geminiBridgeFailureStatus(raw []byte, eventType string, root gjson.Result, stream bool) (int, bool) {
	status := root.Get("response.status").String()
	if status == "" {
		status = root.Get("status").String()
	}
	explicitError := eventType == "error" || eventType == "response.failed" ||
		root.Get("type").String() == "error" || root.Get("type").String() == "response.failed" ||
		root.Get("status").String() == "failed" || root.Get("response.status").String() == "failed"
	for _, choice := range root.Get("choices").Array() {
		if choice.Get("finish_reason").String() == "error" {
			explicitError = true
		}
	}
	// Only buffered answers may carry harmless relay notes; explicit failures always win.
	if !explicitError && (root.Get("error").IsObject() || root.Get("response.error").IsObject() || stream || !geminiBridgeJSONHasAnswer(root)) {
		isError := func(v gjson.Result) bool {
			return v.IsObject() || (v.Type == gjson.String && strings.TrimSpace(v.String()) != "")
		}
		explicitError = isError(root.Get("error")) || isError(root.Get("response.error"))
	}
	if explicitError || eventType == "response.cancelled" || eventType == "response.canceled" || status == "cancelled" || status == "canceled" {
		code := firstNonEmpty(openAIStreamFailedEventErrorCode(raw), gjson.GetBytes(raw, "code").String())
		for _, marker := range []string{eventType, status, code, root.Get("error.type").String(), root.Get("response.error.type").String()} {
			switch strings.ToLower(marker) {
			case "cancelled", "canceled", "response.cancelled", "response.canceled", "content_filter", "content_policy_violation", "safety", "moderation_blocked":
				explicitError = false
			}
		}
		if strings.EqualFold(code, "input_too_small") {
			return http.StatusBadRequest, explicitError
		}
		return openAIStreamFailedEventSemanticStatus(raw, extractGeminiBridgeErrorMessage(raw)), explicitError
	}
	return 0, false
}

func geminiBridgeJSONHasAnswer(root gjson.Result) bool {
	for _, choice := range root.Get("choices").Array() {
		message := choice.Get("message")
		for _, field := range []string{"content", "reasoning_content", "reasoning"} {
			value := message.Get(field)
			if value.Type == gjson.String && strings.TrimSpace(value.String()) != "" {
				return true
			}
		}
		for _, part := range message.Get("content").Array() {
			if strings.TrimSpace(part.Get("text").String()) != "" {
				return true
			}
		}
		if strings.TrimSpace(message.Get("function_call.name").String()) != "" {
			return true
		}
		for _, tool := range message.Get("tool_calls").Array() {
			if strings.TrimSpace(tool.Get("function.name").String()) != "" {
				return true
			}
		}
	}
	return root.Get("status").String() == "completed" && len(root.Get("output").Array()) > 0
}
