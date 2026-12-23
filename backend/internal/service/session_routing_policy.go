package service

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/tidwall/gjson"
)

type sessionRoutingKey struct{}

// A request keeps the policy for its public model across channel mapping,
// retries and post-slot admission. Failure evidence belongs to one account.
type sessionRouting struct {
	policy   string
	affinity string
	hard     sync.Map // account ID -> struct{}
}

func sessionRebindPolicy(cfg GatewayEnhancements, model string) string {
	policy := cfg.RebindPolicy
	if !validGatewayRebind(policy) {
		policy = "legacy"
	}
	model = strings.TrimSpace(model)
	if model == "" {
		return policy
	}
	if exact := cfg.ModelRebind[model]; validGatewayRebind(exact) && !strings.Contains(model, "*") {
		return exact
	}
	longest := -1
	for pattern, override := range cfg.ModelRebind {
		prefix, wildcard := strings.CutSuffix(pattern, "*")
		if wildcard && len(prefix) > longest && !strings.Contains(prefix, "*") && strings.HasPrefix(model, prefix) && validGatewayRebind(override) {
			policy, longest = override, len(prefix)
		}
	}
	return policy
}

func routingFromContext(ctx context.Context) *sessionRouting {
	if ctx == nil {
		return nil
	}
	r, _ := ctx.Value(sessionRoutingKey{}).(*sessionRouting)
	return r
}

func withSessionRouting(ctx context.Context, settings *SettingService, model string) context.Context {
	if ctx == nil || routingFromContext(ctx) != nil {
		return ctx
	}
	if public, ok := RequestedPublicModelFromContext(ctx); ok && public != "" {
		model = public
	}
	cfg := gatewayEnhancements(ctx, settings)
	if cfg.RebindPolicy == "legacy" && len(cfg.ModelRebind) == 0 && cfg.SubagentAffinity == "legacy" {
		return ctx
	}
	return context.WithValue(ctx, sessionRoutingKey{}, &sessionRouting{
		policy: sessionRebindPolicy(cfg, model), affinity: cfg.SubagentAffinity,
	})
}

func (s *GatewayService) WithSessionRouting(ctx context.Context, model string) context.Context {
	if s == nil {
		return ctx
	}
	return withSessionRouting(ctx, s.settingService, model)
}

func (s *OpenAIGatewayService) WithSessionRouting(ctx context.Context, model string) context.Context {
	return withSessionRouting(ctx, s.settingService, model)
}

// WithSessionRoutingForTurn starts a fresh failure scope when a later WS
// turn needs a new account. Its public model may differ from the first frame.
func (s *OpenAIGatewayService) WithSessionRoutingForTurn(ctx context.Context, model string) context.Context {
	cfg := gatewayEnhancements(ctx, s.settingService)
	return context.WithValue(ctx, sessionRoutingKey{}, &sessionRouting{
		policy: sessionRebindPolicy(cfg, model), affinity: cfg.SubagentAffinity,
	})
}

// ShareSessionRouting retains the selector's platform mask but uses the
// attempt's failure evidence and frozen policy for this particular WS turn.
func ShareSessionRouting(ctx, attempt context.Context) context.Context {
	if policy := routingFromContext(attempt); policy != nil {
		return context.WithValue(ctx, sessionRoutingKey{}, policy)
	}
	return ctx
}

func sessionPolicyActive(ctx context.Context) bool {
	r := routingFromContext(ctx)
	return r != nil && r.policy != "legacy"
}

func sessionRebindAlways(ctx context.Context) bool {
	r := routingFromContext(ctx)
	return r != nil && r.policy == "always"
}

func hardSessionFailure(e *UpstreamFailoverError) bool {
	if e == nil || e.RequestScopedTransient || e.ConnectionResetBeforeOutput ||
		e.Scope == GatewayFailureScopeRequest || e.Scope == GatewayFailureScopeProvider ||
		e.Stage == GatewayFailureStageRequestCompatibility {
		return false
	}
	if e.IsCredentialFailure() {
		switch e.Reason {
		case "", GrokCredentialReasonMissing, GrokCredentialReasonRevoked, AntigravityCredentialRejectedReason,
			OpenAIUpstreamAccessStateReason, SystemOneCredentialRejectedReason, vertexServiceAccountNotFoundReason:
			return e.Scope == GatewayFailureScopeAccount
		}
		return false
	}
	if e.StatusCode == http.StatusUnauthorized || e.StatusCode == http.StatusPaymentRequired ||
		e.Reason == OpenAIImagesInsufficientBalanceReason {
		return true
	}
	// A plain 403 can be a WAF denial. A plain 429, Retry-After or a
	// rate_limit_exceeded error says nothing about an exhausted quota.
	if !gjson.ValidBytes(e.ResponseBody) {
		return false
	}
	for _, path := range []string{"error.code", "error.type", "response.error.code", "response.error.type", "detail.code", "code"} {
		switch gjson.GetBytes(e.ResponseBody, path).String() {
		case "invalid_api_key", "token_invalidated", "token_revoked", "account_deactivated", "deactivated_workspace",
			"insufficient_quota", "quota_exceeded", "usage_limit_reached", "billing_hard_limit_reached", "insufficient_balance":
			return true
		}
	}
	return false
}

// RecordSessionRoutingFailure records evidence only. The existing replay
// guards, retry budgets and previous-response ownership still decide retries.
func RecordSessionRoutingFailure(ctx context.Context, accountID int64, e *UpstreamFailoverError) {
	if r := routingFromContext(ctx); r != nil && r.policy == "hard" && accountID > 0 && hardSessionFailure(e) {
		r.hard.Store(accountID, struct{}{})
	}
}

func (r *sessionRouting) mayReplace(ctx context.Context, repo AccountRepository, id int64) bool {
	if id <= 0 {
		return true
	}
	if !KeyAllowsAccount(ctx, id) {
		return false
	}
	if r.policy == "always" {
		return true
	}
	if r.policy != "hard" {
		return false
	}
	if _, ok := r.hard.Load(id); ok {
		return true
	}
	// A previous request may already have taken the original account out
	// of the scheduling pool. Only consult its state on an actual mismatch.
	if repo == nil {
		return false
	}
	a, err := repo.GetByID(ctx, id)
	if err != nil || a == nil || a.ID != id {
		return false
	}
	if a.SupportsAccountQuota() && a.IsQuotaExceeded() {
		return true
	}
	if a.IsOpenAI() {
		now := time.Now()
		for _, window := range []string{"5h", "7d"} {
			if used, ok := resolveOpenAIQuotaUtilization(a.Extra, window, now); ok && used >= 1 {
				return true
			}
		}
	}
	if a.Status == StatusError {
		for _, prefix := range []string{"Authentication failed (401):", "Token revoked (401):", "Unauthorized (401):", "OAuth 401 (no refresh_token):", "Payment required (402):", "Workspace deactivated (402):"} {
			if strings.HasPrefix(a.ErrorMessage, prefix) {
				return true
			}
		}
	}
	return false
}

// compareSessionBinding never clears the binding before a replacement is
// available. Production Redis also protects a concurrent write between GET and CAS.
func compareSessionBinding(ctx context.Context, cache GatewayCache, gid int64, key string, oldID, id int64, ttl time.Duration) (bool, error) {
	if cas, ok := cache.(GatewayStickySessionCompareCache); ok {
		var replace []int64
		if oldID != 0 && oldID != id {
			replace = []int64{oldID}
		}
		return cas.CompareAndBindSessionAccountID(ctx, gid, key, id, replace, ttl)
	}
	err := cache.SetSessionAccountID(ctx, gid, key, id, ttl)
	return err == nil, err
}

func (s *GatewayService) bindSessionByPolicy(ctx context.Context, groupID *int64, key string, id int64, terminalReplaceable ...[]int64) (bool, error) {
	if !sessionPolicyActive(ctx) {
		return false, nil
	}
	if s.cache == nil || key == "" || id <= 0 || !KeyAllowsAccount(ctx, id) {
		return true, nil
	}
	gid := derefGroupID(groupID)
	oldID, err := s.cache.GetSessionAccountID(ctx, gid, key)
	if err != nil && !errors.Is(err, ErrStickySessionNotFound) {
		return true, err
	}
	// A terminal write may only replace this request's failed attempts.
	// An explicitly empty list protects every other concurrent owner.
	if len(terminalReplaceable) != 0 && oldID > 0 && oldID != id && !slices.Contains(terminalReplaceable[0], oldID) {
		return true, nil
	}
	if oldID != id && !routingFromContext(ctx).mayReplace(ctx, s.accountRepo, oldID) {
		return true, nil
	}
	_, err = compareSessionBinding(ctx, s.cache, gid, key, oldID, id, stickySessionTTL)
	return true, err
}
