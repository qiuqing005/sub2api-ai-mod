package service

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"sync/atomic"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

const gatewayEnhancementsKey = "gateway_enhancements"

// The zero policy leaves the existing scheduler and converters in charge.
type GatewayEnhancements struct {
	ClaudeCachePrefix bool              `json:"claude_cache_prefix"`
	RebindPolicy      string            `json:"rebind_policy"`
	ModelRebind       map[string]string `json:"model_rebind"`
	SubagentAffinity  string            `json:"subagent_affinity"`
	RulesEnabled      bool              `json:"rules_enabled"`
	Rules             []GatewayRule     `json:"rules"`
}

// JSON literals are stored as text so the editor can distinguish absent, null,
// false, zero and strings without round-tripping numbers through float64.
type GatewayRule struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Enabled     bool   `json:"enabled"`
	Priority    int    `json:"priority"`
	Model       string `json:"model"`
	Protocol    string `json:"protocol"`
	Platform    string `json:"platform"`
	ChannelID   int64  `json:"channel_id"`
	Header      string `json:"header"`
	HeaderValue string `json:"header_value"`
	WhenPath    string `json:"when_path"`
	WhenValue   string `json:"when_value"`
	Action      string `json:"action"`
	Path        string `json:"path"`
	From        string `json:"from"`
	Value       string `json:"value"`
}

type gatewayPolicySnapshot struct {
	config GatewayEnhancements
	active []GatewayRule
	hits   map[string]*atomic.Uint64
}

func defaultGatewayEnhancements() *GatewayEnhancements {
	return &GatewayEnhancements{
		RebindPolicy: "legacy", ModelRebind: map[string]string{},
		SubagentAffinity: "legacy", Rules: []GatewayRule{},
	}
}

func parseGatewayEnhancements(raw string) *GatewayEnhancements {
	p := defaultGatewayEnhancements()
	if raw == "" || json.Unmarshal([]byte(raw), p) != nil || p.validate() != nil {
		return defaultGatewayEnhancements()
	}
	return p
}

func validGatewayRebind(policy string) bool {
	switch policy {
	case "legacy", "always", "hard", "fixed":
		return true
	}
	return false
}

func validGatewayModelPattern(pattern string) bool {
	return pattern != "" && len(pattern) <= 160 && strings.TrimSpace(pattern) == pattern &&
		!strings.ContainsAny(strings.TrimSuffix(pattern, "*"), "*\r\n\t")
}

func (p *GatewayEnhancements) validate() error {
	if !validGatewayRebind(p.RebindPolicy) || p.ModelRebind == nil || len(p.ModelRebind) > 128 {
		return fmt.Errorf("invalid session rebinding settings")
	}
	if p.SubagentAffinity != "legacy" && p.SubagentAffinity != "independent" && p.SubagentAffinity != "parent" {
		return fmt.Errorf("invalid subagent affinity")
	}
	for pattern, policy := range p.ModelRebind {
		if !validGatewayModelPattern(pattern) || !validGatewayRebind(policy) {
			return fmt.Errorf("invalid model exception")
		}
	}
	if p.Rules == nil || len(p.Rules) > 64 {
		return fmt.Errorf("rules must be an array of at most 64 entries")
	}
	ids := make(map[string]bool, len(p.Rules))
	for i, r := range p.Rules {
		if ids[r.ID] {
			return fmt.Errorf("rule %d: duplicate id", i+1)
		}
		ids[r.ID] = true
		if err := r.validate(); err != nil {
			return fmt.Errorf("rule %d: %w", i+1, err)
		}
	}
	return nil
}

func (p *GatewayEnhancements) writeUpdates(updates map[string]string) error {
	if p == nil {
		return nil
	}
	if err := p.validate(); err != nil {
		return infraerrors.BadRequest("INVALID_GATEWAY_ENHANCEMENTS", err.Error())
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	updates[gatewayEnhancementsKey] = string(raw)
	return nil
}

func newGatewayPolicy(p *GatewayEnhancements, previous *gatewayPolicySnapshot) *gatewayPolicySnapshot {
	snap := &gatewayPolicySnapshot{config: *p, hits: make(map[string]*atomic.Uint64, len(p.Rules))}
	for _, rule := range p.Rules {
		if previous != nil {
			snap.hits[rule.ID] = previous.hits[rule.ID]
		}
		if snap.hits[rule.ID] == nil {
			snap.hits[rule.ID] = &atomic.Uint64{}
		}
		if rule.Enabled && p.RulesEnabled {
			snap.active = append(snap.active, rule)
		}
	}
	sort.SliceStable(snap.active, func(i, j int) bool { return snap.active[i].Priority > snap.active[j].Priority })
	return snap
}

// Snapshots are immutable. Gateway requests never wait for a settings read.
func gatewayEnhancements(_ context.Context, s *SettingService) GatewayEnhancements {
	if s != nil {
		if current := s.gatewayPolicy.Load(); current != nil {
			return current.config
		}
	}
	return GatewayEnhancements{RebindPolicy: "legacy", SubagentAffinity: "legacy"}
}

func (s *SettingService) GatewayRuleHits() map[string]uint64 {
	out := make(map[string]uint64)
	if snap := s.gatewayPolicy.Load(); snap != nil {
		for id, counter := range snap.hits {
			out[id] = counter.Load()
		}
	}
	return out
}

var (
	gatewayRuleID        = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,72}$`)
	gatewayConditionPath = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z_0-9-]*(\.[a-zA-Z_0-9-]+){0,7}$`)
)

func gatewayRuleHeaderAllowed(header string) bool {
	switch http.CanonicalHeaderKey(header) {
	case "User-Agent", "Anthropic-Version", "Anthropic-Beta", "Openai-Beta", "Content-Type",
		"X-Client-Name", "X-Client-Version", "X-Stainless-Lang", "X-Stainless-Os",
		"X-Stainless-Package-Version", "X-App-Name", "X-Source", "Originator":
		return true
	}
	return false
}

func (r GatewayRule) validate() error {
	if !gatewayRuleID.MatchString(r.ID) || strings.TrimSpace(r.Name) == "" || len(r.Name) > 160 ||
		r.Priority < 0 || r.Priority > 9999 || r.ChannelID < 0 || !validGatewayModelPattern(r.Model) {
		return fmt.Errorf("invalid id, name, model, priority or channel")
	}
	switch r.Protocol {
	case "", "responses", "messages", "chat", "gemini":
	default:
		return fmt.Errorf("unknown protocol")
	}
	if r.Platform != "" && !gatewayRuleID.MatchString(r.Platform) {
		return fmt.Errorf("invalid platform")
	}
	if (r.Header != "" && !gatewayRuleHeaderAllowed(r.Header)) || (r.Header == "" && r.HeaderValue != "") ||
		len(r.HeaderValue) > 256 || strings.ContainsAny(r.HeaderValue, "\r\n") {
		return fmt.Errorf("unsupported header condition")
	}
	if (r.WhenPath != "" && (!gatewayConditionPath.MatchString(r.WhenPath) || len(r.WhenPath) > 128)) ||
		(r.WhenValue != "" && (r.WhenPath == "" || !gatewayScalar(r.WhenValue))) {
		return fmt.Errorf("invalid JSON condition")
	}
	if !gatewayTargetAllowed(r.Path) {
		return fmt.Errorf("unsupported parameter path")
	}
	switch r.Action {
	case "delete":
		if r.From != "" || r.Value != "" {
			return fmt.Errorf("delete does not accept a value")
		}
	case "default", "set", "replace":
		if (r.Action == "replace" && !gatewayScalar(r.From)) || (r.Action != "replace" && r.From != "") {
			return fmt.Errorf("invalid replacement condition")
		}
		if !gatewayValueAllowed(r.Path, r.Value) {
			return fmt.Errorf("invalid parameter value")
		}
	default:
		return fmt.Errorf("unknown action")
	}
	return nil
}
