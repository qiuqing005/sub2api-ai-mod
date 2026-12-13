package service

import (
	"encoding/json"
	"strings"

	"github.com/tidwall/gjson"
)

const (
	maxAuditConversationBodyBytes = 2 << 20
	maxAuditConversationJSONBytes = 512 << 10
	maxAuditConversationMessages  = 128
	maxAuditConversationTextRunes = 32 << 10
)

type auditConversationMessage struct {
	Role      string `json:"role"`
	Type      string `json:"type,omitempty"`
	Name      string `json:"name,omitempty"`
	CallID    string `json:"call_id,omitempty"`
	Text      string `json:"text"`
	Truncated bool   `json:"truncated,omitempty"`
}

type auditConversation struct {
	Version   int                        `json:"version"`
	Protocol  string                     `json:"protocol"`
	Messages  []auditConversationMessage `json:"messages"`
	Truncated bool                       `json:"truncated"`
}

type auditConversationBuilder struct {
	snapshot  auditConversation
	remaining int
	unlimited bool
}

// Snapshot only request-provided conversation fields. Never fetch a previous
// response, image URL, or tool resource to reconstruct missing context.
func buildCyberAuditConversation(protocol string, body []byte) string {
	return buildCyberAuditConversationWithLimits(protocol, body, false)
}

func buildCyberAuditConversationFull(protocol string, body []byte) string {
	return buildCyberAuditConversationWithLimits(protocol, body, true)
}

func buildCyberAuditConversationWithLimits(protocol string, body []byte, unlimited bool) string {
	if strings.TrimSpace(protocol) == "" {
		protocol = "unknown"
	}
	b := auditConversationBuilder{
		snapshot:  auditConversation{Version: 1, Protocol: protocol, Messages: []auditConversationMessage{}},
		remaining: maxAuditConversationTextRunes,
		unlimited: unlimited,
	}
	if !unlimited && len(body) > maxAuditConversationBodyBytes {
		b.snapshot.Truncated = true
		return b.marshal()
	}
	if !gjson.ValidBytes(body) {
		return ""
	}
	root := gjson.ParseBytes(body)
	input := root.Get("input")
	messages := root.Get("messages")
	switch protocol {
	case ContentModerationProtocolOpenAIChat, ContentModerationProtocolAnthropicMessages:
		if messages.Exists() {
			input = messages
		}
	case ContentModerationProtocolOpenAIImages:
		input = root.Get("prompt")
	default:
		if !input.Exists() || input.Type == gjson.Null {
			input = messages
		}
	}
	if !input.Exists() || input.Type == gjson.Null {
		input = root.Get("prompt")
	}
	if input.Type == gjson.String {
		b.add("user", "text", "", "", input.String(), false)
	} else {
		b.reverseItems(input, func(item gjson.Result) { b.message(item) })
	}
	// Build newest-first so truncation retains the most recent request context.
	b.content(root.Get("instructions"), "instructions")
	b.content(root.Get("system"), "system")
	for left, right := 0, len(b.snapshot.Messages)-1; left < right; left, right = left+1, right-1 {
		b.snapshot.Messages[left], b.snapshot.Messages[right] = b.snapshot.Messages[right], b.snapshot.Messages[left]
	}
	return b.marshal()
}

func (b *auditConversationBuilder) marshal() string {
	data, err := json.Marshal(b.snapshot)
	if err != nil || (!b.unlimited && len(data) > maxAuditConversationJSONBytes) {
		return ""
	}
	return string(data)
}

func (b *auditConversationBuilder) reverseItems(value gjson.Result, visit func(gjson.Result)) {
	if !value.IsArray() {
		if value.Exists() && value.Type != gjson.Null {
			visit(value)
		}
		return
	}
	var tail [maxAuditConversationMessages]gjson.Result
	count := 0
	if b.unlimited {
		var all []gjson.Result
		value.ForEach(func(_, item gjson.Result) bool {
			all = append(all, item)
			return true
		})
		for index := len(all) - 1; index >= 0; index-- {
			visit(all[index])
		}
		return
	}
	value.ForEach(func(_, item gjson.Result) bool {
		tail[count%len(tail)] = item
		count++
		return true
	})
	start := 0
	if count > len(tail) {
		start = count - len(tail)
		b.snapshot.Truncated = true
	}
	for index := count - 1; index >= start; index-- {
		visit(tail[index%len(tail)])
	}
}

func (b *auditConversationBuilder) message(item gjson.Result) {
	if item.Type == gjson.String {
		b.add("user", "text", "", "", item.String(), false)
		return
	}
	role := item.Get("role").String()
	typ := item.Get("type").String()
	switch {
	case isResponsesToolOutputType(typ):
		b.toolResult(item)
		return
	case typ == "function_call" || typ == "tool_use":
		b.toolCall(item)
		return
	}
	if role == "" {
		if typ == "input_text" {
			role = "user"
		} else {
			role = "unknown"
		}
	}
	// A Chat Completions assistant message places tool calls after its text.
	b.reverseItems(item.Get("tool_calls"), func(call gjson.Result) { b.toolCall(call) })
	if legacy := item.Get("function_call"); legacy.Exists() {
		b.toolCall(legacy)
	}
	if role == "tool" || role == "function" {
		b.add("tool", "tool_result", item.Get("name").String(), item.Get("tool_call_id").String(),
			auditConversationValue(item.Get("content")), false)
		return
	}
	if content := item.Get("content"); content.Exists() {
		b.content(content, role)
	} else if text := item.Get("text"); text.Exists() {
		b.add(role, typ, "", "", text.String(), false)
	} else if summary := item.Get("summary"); summary.Exists() {
		b.add(role, typ, "", "", auditConversationValue(summary), false)
	} else if typ != "" {
		b.add(role, typ, "", "", "[non-text content omitted]", true)
	}
}

func (b *auditConversationBuilder) content(value gjson.Result, role string) {
	if value.Type == gjson.String {
		b.add(role, "text", "", "", value.String(), false)
		return
	}
	b.reverseItems(value, func(block gjson.Result) {
		typ := block.Get("type").String()
		switch {
		case typ == "tool_use" || typ == "function_call":
			b.toolCall(block)
		case isResponsesToolOutputType(typ):
			b.toolResult(block)
		case block.Type == gjson.String:
			b.add(role, "text", "", "", block.String(), false)
		case block.Get("text").Type == gjson.String:
			b.add(role, typ, "", "", block.Get("text").String(), false)
		case block.Get("thinking").Type == gjson.String:
			b.add(role, typ, "", "", block.Get("thinking").String(), false)
		default:
			b.add(role, typ, "", "", "[non-text content omitted]", true)
		}
	})
}

func (b *auditConversationBuilder) toolCall(item gjson.Result) {
	value := item
	if nested := item.Get("function"); nested.IsObject() {
		value = nested
	}
	args := value.Get("arguments")
	if !args.Exists() {
		args = value.Get("input")
	}
	id := item.Get("call_id").String()
	if id == "" {
		id = item.Get("id").String()
	}
	b.add("assistant", "tool_call", value.Get("name").String(), id, auditConversationValue(args), false)
}

func (b *auditConversationBuilder) toolResult(item gjson.Result) {
	output := item.Get("output")
	if !output.Exists() {
		output = item.Get("content")
	}
	if !output.Exists() {
		output = item.Get("tools")
	}
	id := item.Get("call_id").String()
	if id == "" {
		id = item.Get("tool_use_id").String()
	}
	if tools := item.Get("tools"); tools.Exists() && (item.Get("output").Exists() || item.Get("content").Exists()) {
		b.add("tool", item.Get("type").String(), item.Get("name").String(), id, auditConversationValue(tools), false)
	}
	b.add("tool", item.Get("type").String(), item.Get("name").String(), id, auditConversationValue(output), false)
}

func auditConversationValue(value gjson.Result) string {
	if value.Type == gjson.String {
		return value.String()
	}
	return value.Raw
}

func auditConversationPrefix(value string, limit int) (string, bool, int) {
	count := 0
	for offset := range value {
		if count == limit {
			return value[:offset], true, count
		}
		count++
	}
	return value, false, count
}

func (b *auditConversationBuilder) add(role, typ, name, callID, text string, truncated bool) {
	if !b.unlimited && (len(b.snapshot.Messages) >= maxAuditConversationMessages || b.remaining == 0) {
		b.snapshot.Truncated = true
		return
	}
	limit := 4096
	if b.unlimited {
		role, roleCut, _ := auditConversationPrefix(role, 32)
		typ, typeCut, _ := auditConversationPrefix(typ, 48)
		name, nameCut, _ := auditConversationPrefix(name, 64)
		callID, idCut, _ := auditConversationPrefix(callID, 128)
		truncated = truncated || roleCut || typeCut || nameCut || idCut
		b.snapshot.Messages = append(b.snapshot.Messages, auditConversationMessage{
			Role: role, Type: typ, Name: name, CallID: callID, Text: text, Truncated: truncated,
		})
		return
	}
	if b.remaining < limit {
		limit = b.remaining
	}
	text, cut, count := auditConversationPrefix(text, limit)
	b.remaining -= count
	role, roleCut, _ := auditConversationPrefix(role, 32)
	typ, typeCut, _ := auditConversationPrefix(typ, 48)
	name, nameCut, _ := auditConversationPrefix(name, 64)
	callID, idCut, _ := auditConversationPrefix(callID, 128)
	truncated = truncated || cut || roleCut || typeCut || nameCut || idCut
	b.snapshot.Truncated = b.snapshot.Truncated || truncated
	b.snapshot.Messages = append(b.snapshot.Messages, auditConversationMessage{
		Role: role, Type: typ, Name: name, CallID: callID, Text: text, Truncated: truncated,
	})
}

func normalizeAuditConversation(value string) string {
	if len(value) > maxAuditConversationJSONBytes || !json.Valid([]byte(value)) {
		return ""
	}
	// TEXT columns cannot contain literal NUL; JSON escaping remains untouched.
	return strings.ReplaceAll(value, "\x00", "")
}
