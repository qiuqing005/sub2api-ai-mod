package service

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/Wei-Shaw/sub2api/internal/pkg/claude"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

const claudeSizeNoticeContextKey = "claude_size_notice_result"
const claudeSizeNoticePrivateCallKey = "claude_size_notice_private_call"
const ClaudeSizeNoticeUsagePrefix = "claude-size-notice:"

// This is a separate, customer-free upstream call, never a successful result of
// the original request. Text is only for the response writer, not diagnostics.
type ClaudeSizeNoticeResult struct {
	Text     string
	Protocol string
	Stream   bool
	Usage    *ForwardResult
}

func GetClaudeSizeNoticeResult(c *gin.Context) *ClaudeSizeNoticeResult {
	if c == nil {
		return nil
	}
	value, _ := c.Get(claudeSizeNoticeContextKey)
	notice, _ := value.(*ClaudeSizeNoticeResult)
	return notice
}

// Called while the handler still owns user/account admission. Ordinary requests
// retain their streaming path; only a bounded failure explanation is buffered.
func (s *GatewayService) ForwardWithClaudeSizeRecovery(ctx context.Context, c *gin.Context,
	key *APIKey, account *Account, body []byte, protocol string,
	forward func() (*ForwardResult, error),
) (*ForwardResult, error) {
	if !claudeSizeNoticeEnabled(account) || c == nil || c.Request == nil || c.Writer == nil ||
		strings.HasSuffix(strings.TrimRight(c.Request.URL.Path, "/"), "/compact") {
		return forward()
	}
	cache, ok := s.cache.(ClaudeSizeRecoveryCache)
	if !ok {
		return forward()
	}
	model := gjson.GetBytes(body, "model").String()
	if account.Type == AccountTypeAPIKey {
		model = account.GetMappedModel(model)
	} else {
		model = claude.NormalizeModelID(model)
	}
	scope := claudeSizeScope(c, key, account, protocol, model)
	if scope == "" {
		return forward()
	}
	started := time.Now().UnixMicro()
	digest := claudeSizeRejectionKey(scope, account, body, c.Request.Header)
	cacheCtx, cancel := context.WithTimeout(ctx, claudeSizeCacheTimeout)
	rejected, cacheErr := cache.GetClaudeSizeRejection(cacheCtx, digest)
	cancel()
	var result *ForwardResult
	var err error
	sizeBefore := c.Writer.Size()
	if cacheErr == nil && rejected != nil && validClaudeSizeRejection(rejected) {
		copy := *rejected
		copy.Cached = true
		err = &copy
	} else {
		result, err = forward()
	}
	if err == nil {
		if result != nil && !result.ClientDisconnect && ctx.Err() == nil &&
			c.Request.Context().Err() == nil && c.Writer.Status() < 400 {
			hash, count := claudeSizeHistoryHash(body, protocol, 0)
			if hash != "" {
				excerpt := ExtractClaudeNoticeExcerpt(body, protocol)
				if excerpt != "" {
					cacheCtx, cancel := context.WithTimeout(ctx, claudeSizeCacheTimeout)
					_ = cache.PutClaudeSizeCheckpoint(cacheCtx, scope, &ClaudeSizeCheckpoint{
						PrefixHash: hash, Count: count, Excerpt: excerpt, StartedAt: started,
						RequestBytes: int64(len(body)),
					})
					cancel()
				}
			}
		}
		return result, nil
	}
	var sizeErr *ClaudeRequestSizeError
	if !errors.As(err, &sizeErr) || !validClaudeSizeRejection(sizeErr) || ctx.Err() != nil ||
		c.Request.Context().Err() != nil || IsResponseCommitted(c) || c.Writer.Size() != sizeBefore {
		return result, err
	}
	// Never let a duplicate cache hit steal the original request's notice claim.
	// Cached rejections do not initiate notices even after a cooldown expires.
	if sizeErr.Cached {
		return result, err
	}
	cacheCtx, cancel = context.WithTimeout(ctx, claudeSizeCacheTimeout)
	_ = cache.PutClaudeSizeRejection(cacheCtx, digest, sizeErr)
	checkpoint, checkpointErr := cache.GetClaudeSizeCheckpoint(cacheCtx, scope)
	cancel()
	if checkpointErr != nil || checkpoint == nil || checkpoint.NoticeAt > 0 ||
		!claudeSizeCheckpointMatches(checkpoint, body, protocol) {
		return result, err
	}
	cacheCtx, cancel = context.WithTimeout(ctx, claudeSizeCacheTimeout)
	claimed, claimErr := cache.ClaimClaudeSizeNotice(cacheCtx, scope, digest, checkpoint, int64(len(body)))
	cancel()
	if claimErr != nil || !claimed {
		return result, err
	}
	facts := ClaudeSizeNoticeFacts{Size: *sizeErr, ToolResultPresent: ClaudeNoticeHasToolResults(body, protocol)}
	notice := s.callClaudeSizeNotice(ctx, c, account, model, checkpoint.Excerpt, facts)
	if notice != nil {
		notice.Protocol = protocol
		notice.Stream = gjson.GetBytes(body, "stream").Bool()
		c.Set(claudeSizeNoticeContextKey, notice)
	}
	return result, err
}

func validClaudeSizeRejection(value *ClaudeRequestSizeError) bool {
	return value != nil && (value.Kind == "wire_bytes" || value.Kind == "text_bytes" || value.Kind == "context")
}

func claudeSizeNoticeHasTools(body []byte) bool {
	tools := gjson.GetBytes(body, "tools")
	// OAuth normalization adds tools: []; it grants no tool capability.
	return tools.Exists() && (!tools.IsArray() || len(tools.Array()) != 0)
}

func (s *GatewayService) callClaudeSizeNotice(ctx context.Context, c *gin.Context, account *Account,
	model, excerpt string, facts ClaudeSizeNoticeFacts,
) *ClaudeSizeNoticeResult {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	stop := context.AfterFunc(c.Request.Context(), cancel)
	defer stop()
	if ctx.Err() != nil {
		return nil
	}
	body, err := BuildClaudeSizeNoticeRequest(model, excerpt, facts)
	if err != nil {
		return nil
	}
	// Builder metadata/debug side effects must not replace the original failure.
	private := c.Copy()
	private.Keys = make(map[string]any)
	private.Request = c.Request.Clone(ctx)
	private.Request.Header = http.Header{}
	private.Request.Body = http.NoBody
	private.Set(claudeSizeNoticePrivateCallKey, true)
	if account.IsOAuth() {
		var request apicompat.AnthropicRequest
		if json.Unmarshal(body, &request) != nil {
			return nil
		}
		body = s.applyClaudeCodeOAuthMimicryToBody(ctx, private, account, body, request.System, model)
		// No server-side compaction/action is permitted for an explanatory call.
		body, err = sjson.DeleteBytes(body, "context_management")
		if err != nil {
			return nil
		}
	}
	if len(body) > 64*1024 || claudeSizeNoticeHasTools(body) || gjson.GetBytes(body, "tool_choice").Exists() {
		return nil
	}
	token, tokenType, err := s.GetAccessToken(ctx, account)
	if err != nil {
		return nil
	}
	req, forwarded, err := s.buildUpstreamRequest(ctx, private, account, body, token, tokenType, model, false, account.IsOAuth())
	if err != nil {
		return nil
	}
	if len(forwarded) > 64*1024 || claudeSizeNoticeHasTools(forwarded) || gjson.GetBytes(forwarded, "context_management").Exists() {
		_ = req.Body.Close()
		return nil
	}
	proxy := ""
	if account.ProxyID != nil && account.Proxy != nil {
		proxy = account.Proxy.URL()
	}
	started := time.Now()
	resp, err := s.httpUpstream.DoWithTLS(req, proxy, account.ID, account.Concurrency, s.tlsFPProfileService.ResolveTLSProfile(account))
	if resp != nil && resp.Body != nil {
		defer resp.Body.Close()
	}
	if err != nil || resp == nil || resp.Body == nil || resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil
	}
	reply, err := io.ReadAll(io.LimitReader(resp.Body, 64*1024+1))
	if err != nil || len(reply) > 64*1024 {
		return nil
	}
	var response apicompat.AnthropicResponse
	if json.Unmarshal(reply, &response) != nil {
		return nil
	}
	notice := &ClaudeSizeNoticeResult{}
	var usage ClaudeUsage
	mergeAnthropicUsage(&usage, response.Usage)
	if usage.hasObservedTokens() {
		notice.Usage = &ForwardResult{RequestID: ClaudeSizeNoticeUsagePrefix + uuid.NewString(),
			UpstreamHeaders: resp.Header.Clone(), Model: model, UpstreamModel: model,
			Usage: usage, Duration: time.Since(started),
			ReasoningEffort: NormalizeClaudeOutputEffort(gjson.GetBytes(forwarded, "output_config.effort").String())}
	}
	if ctx.Err() != nil {
		return notice
	}
	text, err := ValidateClaudeSizeNoticeResponse(&response)
	if err == nil {
		notice.Text = text
	}
	return notice
}
