package service

import (
	"context"
	"strings"
	"time"
)

type openAITransientProbeContextKey struct{}
type openAITransientTraceContextKey struct{}

// Used synchronously by a single selection; not stored with the account.
type openAITransientTrace struct {
	sawAvailable   bool
	strictPrevious string
	owner          int64
}

func transientSelectionTrace(ctx context.Context) *openAITransientTrace {
	trace, _ := ctx.Value(openAITransientTraceContextKey{}).(*openAITransientTrace)
	return trace
}

type openAITransientProbe struct {
	key   openAIAccountModelKey
	until time.Time
}

// Run only after ordinary selection (including any existing proxy-only
// fallback) is exhausted. Do not combine a model exception with a proxy
// exception. Discovery neither takes a slot nor changes a session binding.
func (s *OpenAIGatewayService) onlyTransientProbe(ctx context.Context, req OpenAIAccountScheduleRequest) (openAITransientProbe, bool) {
	var candidate openAITransientProbe
	trace := transientSelectionTrace(ctx)
	if trace == nil || !trace.sawAvailable || ctx.Err() != nil || s.concurrencyService == nil {
		return candidate, false
	}
	ctx = s.withOpenAIQuotaAutoPauseContext(ctx)
	ctx = s.withOpenAIProfitControlGate(ctx, req.GroupID)
	req.RequirePrivacySet = s.openAIGroupRequiresPrivacySet(ctx, req.GroupID)
	if s.checkChannelPricingRestriction(ctx, req.GroupID, req.RequestedModel) {
		return candidate, false
	}
	accounts, err := s.listSchedulableAccounts(ctx, req.GroupID, req.Platform)
	if err != nil {
		return candidate, false
	}
	state := s.getOpenAIAccountModelTransientState()
	scheduler := defaultOpenAIAccountScheduler{service: s}
	for i := range accounts {
		a := &accounts[i]
		if trace.owner != 0 && trace.owner != a.ID {
			continue
		}
		if _, excluded := req.ExcludedIDs[a.ID]; excluded || a.Platform != PlatformOpenAI || !a.IsSchedulable() ||
			accountPersistedSchedulingCooldownActive(a) ||
			!isOpenAICompatibleAccountEligibleForRequest(ctx, a, req.Platform, req.RequestedModel, req.RequireCompact, req.RequiredCapability) ||
			!scheduler.isAccountTransportCompatible(a, req.RequiredTransport) {
			continue
		}
		key, ok := openAIAccountModelTransientKey(a.ID, canonicalOpenAIAccountSchedulingModel(a, req.RequestedModel))
		if !ok {
			continue
		}
		until, _ := state.cooldown(key, time.Now())
		p := openAITransientProbe{key: key, until: until}
		if !scheduler.isAccountRequestCompatible(context.WithValue(ctx, openAITransientProbeContextKey{}, p), a, req) {
			continue
		}
		if p.until.IsZero() || candidate.key.AccountID != 0 {
			return openAITransientProbe{}, false
		}
		candidate = p
	}
	if candidate.key.AccountID == 0 || ctx.Err() != nil {
		return candidate, false
	}
	if id := strings.TrimSpace(req.PreviousResponseID); id != "" && !req.PreviousResponseCanMove {
		owner, err := s.getOpenAIWSStateStore().GetResponseAccount(ctx, derefGroupID(req.GroupID), id)
		if err != nil || owner != candidate.key.AccountID {
			return candidate, false
		}
	}
	return candidate, state.claimProbe(candidate.key, candidate.until)
}
