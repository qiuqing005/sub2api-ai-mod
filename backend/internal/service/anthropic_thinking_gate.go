package service

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// Scope the fork's compatibility rule to the reported model families.
// A date suffix is not a minor version, and Haiku is not covered by this rule.
const claudeAdaptiveThinkingMinMinor = 5

var anthropicAdaptiveVersionRe = regexp.MustCompile(`(?:^|[./:])claude-(?:opus|sonnet)-5[-.]([0-9]{1,2})(?:$|[-:/])`)
var anthropicAdaptiveFableRe = regexp.MustCompile(`(?:^|[./:])claude-fable-5(?:[-.]1)?(?:$|:|-(?:latest|v[0-9]|[0-9]{8}(?:$|:)))`)

func anthropicModelRequiresAdaptiveThinking(modelID string) bool {
	if modelID == "" {
		return false
	}
	lower := strings.ToLower(strings.TrimSpace(modelID))
	if anthropicAdaptiveFableRe.MatchString(lower) {
		return true
	}
	matches := anthropicAdaptiveVersionRe.FindStringSubmatch(lower)
	if matches == nil {
		return false
	}
	minor, _ := strconv.Atoi(matches[1])
	return minor >= claudeAdaptiveThinkingMinMinor
}

// sanitizeAnthropicThinkingForModel 修正直连 Anthropic 路径上的 thinking 协议漂移：
// 对已不接受 "enabled" 的模型把 thinking.type 换成 "adaptive"。
//
// 为什么连 budget_tokens 一起删：
//   - adaptive 的语义是「由模型自决思考预算」，budget_tokens 对它没有作用，删掉不丢语义；
//   - 上游把 adaptive 和 output_config.effort 组合在一起描述，没有定义 adaptive 下的
//     budget_tokens，留着只多一个被拒的可能。
//
// 只动 thinking 一个对象，其余字段字节级原样保留；无命中时返回原切片。
func sanitizeAnthropicThinkingForModel(body []byte, modelID string) []byte {
	if len(body) == 0 || !anthropicModelRequiresAdaptiveThinking(modelID) {
		return body
	}

	thinking := gjson.GetBytes(body, "thinking")
	if !thinking.IsObject() || thinking.Get("type").String() != "enabled" {
		return body
	}

	out := body
	changed := false
	if next, err := sjson.SetBytes(out, "thinking.type", "adaptive"); err == nil {
		out = next
		changed = true
	}
	if thinking.Get("budget_tokens").Exists() {
		if next, err := sjson.DeleteBytes(out, "thinking.budget_tokens"); err == nil {
			out = next
			changed = true
		}
	}
	if !changed {
		return body
	}
	return out
}
