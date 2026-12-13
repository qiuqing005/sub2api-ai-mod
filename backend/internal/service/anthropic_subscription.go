package service

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

type AnthropicSubscription struct {
	Tier          string     `json:"tier"`
	RateLimitTier string     `json:"rate_limit_tier,omitempty"`
	Status        string     `json:"status,omitempty"`
	ExpiresAt     *time.Time `json:"expires_at,omitempty"`
	ObservedAt    time.Time  `json:"observed_at"`
}

type anthropicSubscriptionFetcher interface {
	FetchSubscriptionWithOptions(context.Context, *ClaudeUsageFetchOptions) (*AnthropicSubscription, error)
}

type anthropicSubscriptionCache struct {
	identity string
	value    *AnthropicSubscription
	at       time.Time
}

// ParseAnthropicSubscription projects only subscription fields. Token expiry,
// quota reset and billing renewal instants are deliberately not expiry dates.
func ParseAnthropicSubscription(raw []byte) (*AnthropicSubscription, error) {
	type subscriptionFields struct {
		Type         string `json:"subscription_type"`
		Status       string `json:"subscription_status"`
		ExpiresAt    string `json:"subscription_expires_at"`
		Subscription struct {
			Type      string `json:"type"`
			Status    string `json:"status"`
			ExpiresAt string `json:"expires_at"`
		} `json:"subscription"`
	}
	var profile struct {
		subscriptionFields
		Account struct {
			HasPro bool `json:"has_claude_pro"`
			HasMax bool `json:"has_claude_max"`
		} `json:"account"`
		Organization struct {
			subscriptionFields
			Type          string `json:"organization_type"`
			RateLimitTier string `json:"rate_limit_tier"`
			BillingType   string `json:"billing_type"`
		} `json:"organization"`
	}
	if err := json.Unmarshal(raw, &profile); err != nil {
		return nil, fmt.Errorf("decode Anthropic subscription: %w", err)
	}
	org := profile.Organization
	result := &AnthropicSubscription{ObservedAt: time.Now().UTC()}
	if len(org.RateLimitTier) <= 100 {
		result.RateLimitTier = org.RateLimitTier
	}
	for _, value := range []string{org.RateLimitTier, org.Type, org.subscriptionFields.Type, org.Subscription.Type, profile.subscriptionFields.Type, profile.Subscription.Type, org.BillingType} {
		v := strings.ToLower(strings.TrimSpace(value))
		switch {
		case strings.Contains(v, "max") && strings.Contains(v, "20x"):
			result.Tier = "MAX_20X"
		case strings.Contains(v, "max") && strings.Contains(v, "5x"):
			result.Tier = "MAX_5X"
		case v == "max" || v == "claude_max" || strings.HasPrefix(v, "default_claude_max"):
			result.Tier = "MAX"
		case v == "pro" || v == "claude_pro" || strings.HasPrefix(v, "default_claude_pro"):
			result.Tier = "PRO"
		case v == "team" || v == "claude_team" || strings.HasPrefix(v, "default_claude_team"):
			result.Tier = "TEAM"
		case v == "enterprise" || v == "claude_enterprise" || strings.HasPrefix(v, "default_claude_enterprise"):
			result.Tier = "ENTERPRISE"
		case v == "free" || v == "claude_free":
			result.Tier = "FREE"
		}
		if result.Tier != "" {
			break
		}
	}
	if result.Tier == "" {
		if profile.Account.HasMax {
			result.Tier = "MAX"
		} else if profile.Account.HasPro {
			result.Tier = "PRO"
		}
	}
	for _, status := range []string{org.Status, org.Subscription.Status, profile.Status, profile.Subscription.Status} {
		switch strings.ToLower(status) {
		case "active", "canceled", "cancelled", "expired", "trialing", "past_due":
			result.Status = strings.ToLower(status)
		}
		if result.Status != "" {
			break
		}
	}
	for _, value := range []string{org.ExpiresAt, org.Subscription.ExpiresAt, profile.ExpiresAt, profile.Subscription.ExpiresAt} {
		if date, err := time.Parse(time.RFC3339, value); err == nil && !date.IsZero() {
			result.ExpiresAt = &date
			break
		}
	}
	return result, nil
}

func (s *AccountUsageService) addAnthropicSubscription(ctx context.Context, account *Account, usage *UsageInfo, active bool) {
	if account == nil || usage == nil || account.Platform != PlatformAnthropic {
		return
	}
	usage.AnthropicSubscription = nil
	credential := account.GetCredential("refresh_token")
	if credential == "" {
		credential = account.GetCredential("access_token")
	}
	identity := fmt.Sprintf("%x", sha256.Sum256([]byte(credential)))
	var saved AnthropicSubscription
	if raw, err := json.Marshal(account.Extra["anthropic_subscription"]); err == nil && json.Unmarshal(raw, &saved) == nil && !saved.ObservedAt.IsZero() && account.Extra["anthropic_subscription_identity"] == identity {
		usage.AnthropicSubscription = &saved
	}
	if !account.CanGetUsage() || account.GetCredential("access_token") == "" || s.cache == nil || account.IsSyntheticUITest() {
		return
	}
	fetcher, ok := s.usageFetcher.(anthropicSubscriptionFetcher)
	if !ok {
		return
	}
	useCache := func() bool {
		if cached, exists := s.cache.subscriptionCache.Load(account.ID); exists {
			entry := cached.(*anthropicSubscriptionCache)
			ttl := time.Hour
			if entry.value == nil {
				ttl = time.Minute
			}
			if entry.identity == identity && time.Since(entry.at) < ttl {
				if entry.value != nil {
					usage.AnthropicSubscription = entry.value
				}
				return true
			}
		}
		return false
	}
	if useCache() {
		return
	}
	if !active && usage.AnthropicSubscription != nil && time.Since(saved.ObservedAt) < time.Hour {
		return
	}
	value, _, _ := s.cache.subscriptionFlight.Do(fmt.Sprintf("%d:%s", account.ID, identity), func() (any, error) {
		if useCache() {
			return usage.AnthropicSubscription, nil
		}
		fetchCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		opts := s.claudeUsageOptions(fetchCtx, account)
		profile, err := fetcher.FetchSubscriptionWithOptions(fetchCtx, opts)
		entry := &anthropicSubscriptionCache{identity: identity, at: time.Now()}
		if err == nil && profile != nil {
			entry.value = profile
			if s.accountRepo != nil {
				_ = s.accountRepo.UpdateExtra(fetchCtx, account.ID, map[string]any{"anthropic_subscription": profile, "anthropic_subscription_identity": identity})
			}
		}
		s.cache.subscriptionCache.Store(account.ID, entry)
		return entry.value, nil
	})
	if profile, ok := value.(*AnthropicSubscription); ok && profile != nil {
		usage.AnthropicSubscription = profile
	}
}
