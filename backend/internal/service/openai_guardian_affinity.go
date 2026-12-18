package service

import (
	"context"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

const (
	codexAutoReviewModel      = "codex-auto-review"
	openAISubagentHeader      = "x-openai-subagent"
	codexParentThreadIDHeader = "x-codex-parent-thread-id"
	codexTurnMetadataHeader   = "x-codex-turn-metadata"
)

type openAIGuardianParentAffinityContextKey struct{}

type openAIGuardianParentAffinity struct {
	currentSessionHash string
	legacySessionHash  string
	ordinary           bool
}

// WithOpenAIGuardianParentAffinity records a Codex review request's parent
// thread as a routing hint. The hint is resolved against the current group's
// sticky-session namespace later; client headers never carry an account ID.
func WithOpenAIGuardianParentAffinity(ctx context.Context, c *gin.Context, body []byte, requestedModel string) context.Context {
	ctx, _ = withCodexRoutingSession(ctx, c, body, requestedModel, "")
	return ctx
}

// WithOpenAISessionRouting changes only the scheduler's session key. The
// upstream session, continuation ownership and WS execution scope are separate.
func (s *OpenAIGatewayService) WithOpenAISessionRouting(ctx context.Context, c *gin.Context, body []byte, model, sessionHash string) (context.Context, string) {
	ctx = s.WithSessionRouting(ctx, model)
	if c != nil && c.Request != nil && openAILegacySessionHashFromContext(ctx) == "" {
		// WS takes its connection context before GenerateSessionHash populates Gin.
		ctx = withOpenAILegacySessionHash(ctx, openAILegacySessionHashFromContext(c.Request.Context()))
	}
	return withCodexRoutingSession(ctx, c, body, model, sessionHash)
}

func withoutCodexBinding(ctx context.Context) (context.Context, string) {
	// A pool-mode retry can synthesize a fresh primary key later. It must
	// not dual-write that transient assignment into the shared legacy key.
	return context.WithValue(ctx, openAILegacySessionHashKey, ""), ""
}

func withCodexRoutingSession(ctx context.Context, c *gin.Context, body []byte, model, sessionHash string) (context.Context, string) {
	reviewModel := strings.EqualFold(strings.TrimSpace(model), codexAutoReviewModel)
	r := routingFromContext(ctx)
	if ctx == nil || c == nil || c.Request == nil || !reviewModel && (r == nil || r.affinity != "parent" && r.affinity != "independent") {
		return ctx, sessionHash
	}

	for _, name := range []string{openAISubagentHeader, codexParentThreadIDHeader, codexTurnMetadataHeader, openAIWSThreadIDHeader} {
		if len(c.Request.Header.Values(name)) > 1 {
			return withoutCodexBinding(ctx)
		}
	}
	headerMetadata := c.GetHeader(codexTurnMetadataHeader)
	metadata := openAIRequestPayloadView(body).Get("client_metadata")
	bodyMetadata := metadata.Get(codexTurnMetadataHeader).String()
	kind := ""
	for _, candidate := range []string{
		c.GetHeader(openAISubagentHeader),
		metadata.Get(openAISubagentHeader).String(),
		codexSubagentKindFromMetadata(headerMetadata),
		codexSubagentKindFromMetadata(bodyMetadata),
	} {
		candidate = strings.ToLower(strings.TrimSpace(candidate))
		if candidate == "" {
			continue
		}
		if kind != "" && candidate != kind {
			return withoutCodexBinding(ctx)
		}
		kind = candidate
	}
	if kind == "" || reviewModel != (kind == "guardian" || kind == "review") {
		return ctx, sessionHash
	}
	parentID := ""
	for _, candidate := range []string{
		strings.TrimSpace(c.GetHeader(codexParentThreadIDHeader)),
		strings.TrimSpace(metadata.Get(codexParentThreadIDHeader).String()),
		codexParentThreadIDFromMetadata(headerMetadata),
		codexParentThreadIDFromMetadata(bodyMetadata),
	} {
		if candidate == "" {
			continue
		}
		if parentID != "" && parentID != candidate {
			return withoutCodexBinding(ctx)
		}
		parentID = candidate
	}
	if !reviewModel && r.affinity == "independent" {
		// Codex can send the same session-id for every thread. A missing
		// child ID must not fall back to a shared parent key.
		thread := resolveOpenAIWSClientThreadID(c, nil)
		for _, candidate := range []string{codexTurnMetadataThreadID(headerMetadata), metadata.Get("thread-id").String(), metadata.Get("thread_id").String(), codexTurnMetadataThreadID(bodyMetadata)} {
			candidate = strings.TrimSpace(candidate)
			if candidate != "" {
				if thread != "" && thread != candidate {
					return withoutCodexBinding(ctx)
				}
				thread = candidate
			}
		}
		if thread == "" && parentID != "" {
			thread = explicitOpenAIHeaderSessionID(c)
		}
		if thread == "" || thread == parentID {
			return withoutCodexBinding(ctx)
		}
		current, legacy := deriveOpenAISessionHashes("codex:child:" + thread)
		return withOpenAILegacySessionHash(ctx, legacy), current
	}

	currentHash, legacyHash := deriveOpenAISessionHashes(parentID)
	if currentHash == "" {
		if !reviewModel {
			return withoutCodexBinding(ctx)
		}
		return ctx, sessionHash
	}
	if !reviewModel {
		// Parent mode is entirely read-only, including during busy spillover.
		sessionHash = ""
	}
	return context.WithValue(ctx, openAIGuardianParentAffinityContextKey{}, openAIGuardianParentAffinity{
		currentSessionHash: currentHash,
		legacySessionHash:  legacyHash,
		ordinary:           !reviewModel,
	}), sessionHash
}

func codexParentThreadIDFromMetadata(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || !gjson.Valid(raw) {
		return ""
	}
	return strings.TrimSpace(gjson.Get(raw, "parent_thread_id").String())
}

func codexSubagentKindFromMetadata(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || !gjson.Valid(raw) {
		return ""
	}
	return strings.TrimSpace(gjson.Get(raw, "subagent_kind").String())
}

func openAIGuardianParentAffinityFromContext(ctx context.Context) (openAIGuardianParentAffinity, bool) {
	if ctx == nil {
		return openAIGuardianParentAffinity{}, false
	}
	affinity, ok := ctx.Value(openAIGuardianParentAffinityContextKey{}).(openAIGuardianParentAffinity)
	return affinity, ok && affinity.currentSessionHash != ""
}

func ordinaryCodexParent(ctx context.Context) bool {
	hint, ok := openAIGuardianParentAffinityFromContext(ctx)
	return ok && hint.ordinary
}

func codexParentLayer(ctx context.Context) string {
	if ordinaryCodexParent(ctx) {
		return openAIAccountScheduleLayerSubagentParent
	}
	return openAIAccountScheduleLayerGuardianParent
}

func excludeBusyCodexParent(excluded map[int64]struct{}, parentID int64) map[int64]struct{} {
	ids := cloneExcludedAccountIDs(excluded)
	if ids == nil {
		ids = make(map[int64]struct{})
	}
	ids[parentID] = struct{}{}
	return ids
}

func preserveOpenAIGuardianParentBinding(ctx context.Context, sessionHash string) bool {
	affinity, ok := openAIGuardianParentAffinityFromContext(ctx)
	if !ok {
		return false
	}
	sessionHash = strings.TrimSpace(sessionHash)
	return affinity.ordinary || sessionHash != "" && (sessionHash == affinity.currentSessionHash || sessionHash == affinity.legacySessionHash)
}

func (s *OpenAIGatewayService) resolveOpenAIGuardianParentAccountID(ctx context.Context, groupID *int64) int64 {
	if s == nil || s.cache == nil {
		return 0
	}
	affinity, ok := openAIGuardianParentAffinityFromContext(ctx)
	if !ok {
		return 0
	}
	lookupCtx := withOpenAILegacySessionHash(ctx, affinity.legacySessionHash)
	accountID, err := s.getStickySessionAccountID(lookupCtx, groupID, affinity.currentSessionHash)
	if err != nil || accountID <= 0 || !KeyAllowsAccount(ctx, accountID) {
		return 0
	}
	return accountID
}
