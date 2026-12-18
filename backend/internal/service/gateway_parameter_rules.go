package service

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/MoeForge/moego/ojson"
	"github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/gin-gonic/gin"
)

type GatewayRuleInput struct {
	Model     string            `json:"model"`
	Platform  string            `json:"platform"`
	ChannelID int64             `json:"channel_id"`
	Protocol  string            `json:"protocol"`
	Headers   map[string]string `json:"headers,omitempty"`
	Body      json.RawMessage   `json:"body"`
}

type GatewayRulePreview struct {
	Body json.RawMessage `json:"body"`
	Hits []string        `json:"hits"`
}

func gatewayScalar(raw string) bool {
	return len(raw) <= 512 && ojson.Valid(raw) && ojson.Parse(raw).Type != ojson.JSON
}

var gatewayToolField = regexp.MustCompile(`^tools\.(\*|0|[1-9][0-9]{0,2})\.(external_web_access|strict|function\.strict|defer_loading|search_context_size)$`)

// The editor cannot change routing, billing, auth, message history, identity,
// stream framing or tool definitions. Only bounded inference options are writable.
func gatewayTargetAllowed(path string) bool {
	switch path {
	case "max_tokens", "max_output_tokens", "max_completion_tokens", "temperature", "top_p",
		"top_k", "parallel_tool_calls", "external_web_access", "reasoning.effort", "reasoning_effort",
		"output_config.effort", "reasoning.summary", "text.verbosity", "frequency_penalty",
		"presence_penalty", "seed", "generationConfig.temperature", "generationConfig.topP",
		"generationConfig.topK", "generationConfig.maxOutputTokens", "generationConfig.thinkingConfig.thinkingLevel":
		return true
	}
	return gatewayToolField.MatchString(path)
}

func gatewayValueAllowed(path, raw string) bool {
	if !gatewayScalar(raw) {
		return false
	}
	v := ojson.Parse(raw)
	key := path[strings.LastIndexByte(path, '.')+1:]
	switch key {
	case "parallel_tool_calls", "external_web_access", "strict", "defer_loading":
		return v.IsBool()
	case "effort", "reasoning_effort", "thinkingLevel":
		switch strings.ToLower(v.Str) {
		case "none", "minimal", "low", "medium", "high", "xhigh", "max":
			return true
		}
		return false
	case "summary":
		return v.Str == "auto" || v.Str == "concise" || v.Str == "detailed"
	case "verbosity", "search_context_size":
		return v.Str == "low" || v.Str == "medium" || v.Str == "high"
	case "temperature":
		return v.Type == ojson.Number && v.Num >= 0 && v.Num <= 2
	case "top_p", "topP":
		return v.Type == ojson.Number && v.Num >= 0 && v.Num <= 1
	case "frequency_penalty", "presence_penalty":
		return v.Type == ojson.Number && v.Num >= -2 && v.Num <= 2
	default:
		n, err := strconv.ParseInt(v.Raw, 10, 32)
		return err == nil && (key == "seed" || (n > 0 && n <= 1<<20))
	}
}

func gatewayRuleEqual(left ojson.Result, raw string) bool {
	if !left.Exists() {
		return false
	}
	right := ojson.Parse(raw)
	if left.Type == ojson.String && right.Type == ojson.String {
		return left.Str == right.Str
	}
	return left.Raw == right.Raw
}

func (r GatewayRule) matches(input GatewayRuleInput, headers http.Header, lockedEffort bool) bool {
	if r.Protocol != "" && r.Protocol != input.Protocol || r.Platform != "" && r.Platform != input.Platform ||
		r.ChannelID != 0 && r.ChannelID != input.ChannelID {
		return false
	}
	if strings.HasSuffix(r.Model, "*") {
		if !strings.HasPrefix(input.Model, strings.TrimSuffix(r.Model, "*")) {
			return false
		}
	} else if r.Model != input.Model {
		return false
	}
	if lockedEffort && (strings.HasSuffix(r.Path, "effort") || strings.HasSuffix(r.Path, "thinkingLevel")) {
		return false
	}
	if r.Header != "" {
		value := headers.Get(r.Header)
		if value == "" || r.HeaderValue != "" && value != r.HeaderValue {
			return false
		}
	}
	return true
}

// Resolve conditions against the unmodified attempt. Highest priority wins
// per concrete path, including when an indexed rule overlaps a wildcard.
func (snap *gatewayPolicySnapshot) rewrite(ctx context.Context, input GatewayRuleInput, headers http.Header, lockedEffort bool) (GatewayRulePreview, error) {
	result := GatewayRulePreview{Body: input.Body, Hits: []string{}}
	if snap == nil || len(snap.active) == 0 {
		return result, nil
	}
	var doc *ojson.Doc
	var root ojson.Result
	claimed := make(map[string]bool)
	for _, rule := range snap.active {
		if !rule.matches(input, headers, lockedEffort) {
			continue
		}
		if doc == nil {
			root = ojson.Parse(openAIWSPayloadStringView(input.Body))
			if !root.IsObject() || !openAIRequestPatchObjectIsSmall(root) || !ojson.ValidBytes(input.Body) {
				return result, fmt.Errorf("expected a valid, bounded JSON object")
			}
			doc = ojson.NewDoc(input.Body)
		}
		if rule.WhenPath != "" {
			field := root.Get(rule.WhenPath)
			if !field.Exists() || rule.WhenValue != "" && !gatewayRuleEqual(field, rule.WhenValue) {
				continue
			}
		}
		hit := false
		edit := func(path string, before ojson.Result) error {
			if claimed[path] || before.Type == ojson.JSON {
				return nil
			}
			if (rule.Action == "default" && before.Exists()) ||
				(rule.Action == "replace" && !gatewayRuleEqual(before, rule.From)) ||
				(rule.Action == "delete" && !before.Exists()) {
				return nil
			}
			if len(claimed) >= 512 {
				return fmt.Errorf("too many parameter edits")
			}
			claimed[path] = true
			if rule.Action == "delete" {
				hit = true
				return doc.Delete(path)
			}
			if gatewayRuleEqual(before, rule.Value) {
				return nil
			}
			hit = true
			return doc.SetRaw(path, rule.Value)
		}
		if toolPath, ok := strings.CutPrefix(rule.Path, "tools."); ok {
			index, field, _ := strings.Cut(toolPath, ".")
			tools := root.Get("tools")
			if !tools.IsArray() {
				continue
			}
			var editErr error
			n := 0
			tools.ForEach(func(_, tool ojson.Result) bool {
				if n >= 512 {
					editErr = fmt.Errorf("too many tools to rewrite")
					return false
				}
				pos := strconv.Itoa(n)
				n++
				if !tool.IsObject() || index != "*" && index != pos {
					return true
				}
				before := tool.Get(field)
				// Never manufacture a tool or change a function's shape.
				if !before.Exists() {
					typ := tool.Get("type").Str
					switch field {
					case "function.strict":
						if typ != "function" || !tool.Get("function").IsObject() {
							return true
						}
					case "strict":
						if typ != "function" || tool.Get("function").Exists() {
							return true
						}
					case "external_web_access", "search_context_size":
						if typ != "web_search" && typ != "web_search_preview" {
							return true
						}
					default:
						return true
					}
				}
				if !openAIRequestPatchObjectIsSmall(tool) {
					return true
				}
				editErr = edit("tools."+pos+"."+field, before)
				return editErr == nil
			})
			if editErr != nil {
				return result, editErr
			}
		} else {
			validParent := true
			for parent, _, ok := strings.Cut(rule.Path, "."); ok; {
				v := root.Get(parent)
				if v.Exists() && (!v.IsObject() || !openAIRequestPatchObjectIsSmall(v)) {
					validParent = false
					break
				}
				rest := rule.Path[len(parent)+1:]
				next, _, more := strings.Cut(rest, ".")
				ok, parent = more, parent+"."+next
			}
			if !validParent {
				continue
			}
			if err := edit(rule.Path, root.Get(rule.Path)); err != nil {
				return result, err
			}
		}
		if hit {
			result.Hits = append(result.Hits, rule.ID)
		}
	}
	if len(result.Hits) > 0 {
		if doc.Len() > len(input.Body)+65536 {
			return result, fmt.Errorf("parameter edits exceed growth limit")
		}
		if err := httputil.ReserveRequestBodyMemory(ctx, int64(doc.Len())); err != nil {
			return result, err
		}
		result.Body = doc.Bytes()
	}
	return result, nil
}

const gatewayRuleReservationKey = "gateway_rule_attempt_bytes"

func (s *SettingService) ApplyGatewayRules(c *gin.Context, key *APIKey, account *Account, mapping ChannelMappingResult, model, protocol string, body []byte) []byte {
	if s == nil || c == nil || c.Request == nil || account == nil {
		return body
	}
	snap := s.gatewayPolicy.Load()
	if snap == nil || len(snap.active) == 0 {
		return body
	}
	// Attempts (including WS turns) are serialized. A previous rewritten
	// body never becomes the source of the next attempt. The last reservation
	// falls under normal request cleanup.
	ctx := c.Request.Context()
	if held := c.GetInt64(gatewayRuleReservationKey); held > 0 {
		httputil.ReleaseRequestBodyMemory(ctx, held)
		c.Set(gatewayRuleReservationKey, int64(0))
	}
	// Per-group admission ran before selection. Never undo a cap or mapping.
	locked := key != nil && key.Group != nil && (key.Group.MaxReasoningEffort != "" || len(key.Group.ReasoningEffortMappings) != 0)
	out, err := snap.rewrite(ctx, GatewayRuleInput{
		Model: model, Protocol: protocol, Platform: account.Platform, ChannelID: mapping.ChannelID, Body: body,
	}, c.Request.Header, locked)
	if err != nil {
		return body
	}
	if len(out.Hits) != 0 {
		c.Set(gatewayRuleReservationKey, int64(len(out.Body)))
	}
	for _, id := range out.Hits {
		snap.hits[id].Add(1)
	}
	return out.Body
}

func (s *OpenAIGatewayService) ApplyGatewayRules(c *gin.Context, key *APIKey, account *Account, mapping ChannelMappingResult, model, protocol string, body []byte) []byte {
	return s.settingService.ApplyGatewayRules(c, key, account, mapping, model, protocol, body)
}

func PreviewGatewayRules(ctx context.Context, config GatewayEnhancements, input GatewayRuleInput) (GatewayRulePreview, error) {
	if err := config.validate(); err != nil {
		return GatewayRulePreview{}, err
	}
	if len(input.Body) > 128<<10 || !ojson.ValidBytes(input.Body) || !ojson.ParseBytes(input.Body).IsObject() {
		return GatewayRulePreview{}, fmt.Errorf("expected a JSON object up to 128 KiB")
	}
	headers := make(http.Header)
	for key, value := range input.Headers {
		if !gatewayRuleHeaderAllowed(key) {
			return GatewayRulePreview{}, fmt.Errorf("unsupported header")
		}
		headers.Set(key, value)
	}
	return newGatewayPolicy(&config, nil).rewrite(ctx, input, headers, false)
}
