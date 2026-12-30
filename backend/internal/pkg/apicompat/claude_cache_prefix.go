package apicompat

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/tidwall/gjson"
)

// ClaudeCachePrefix is scoped to one conversion. Source is the request before
// tool lowering (or the Chat -> Responses bridge), never a previous request.
type ClaudeCachePrefix struct {
	Source      []byte
	Chat        bool
	MidSystem   bool
	InlineTools bool

	UsedSystem bool
	UsedTools  bool

	system       []AnthropicContentBlock
	cacheControl *AnthropicCacheControl
	items        []gjson.Result
	versions     []claudeToolVersion
	turns        map[int][]any
	top          []AnthropicTool
	tools        []AnthropicTool
	choice       gjson.Result
}

func claudeMarker(src gjson.Result) *AnthropicCacheControl {
	cc := src.Get("cache_control")
	if !cc.IsObject() || cc.Get("type").String() != "ephemeral" {
		return nil
	}
	ttl := cc.Get("ttl").String()
	if ttl != "" && ttl != "5m" && ttl != "1h" {
		return nil
	}
	return &AnthropicCacheControl{Type: "ephemeral", TTL: ttl}
}

type claudeToolVersion struct {
	at   int
	tool AnthropicTool
}

// HasToolChanges excludes Chat requests and ordinary static tool lists.
func (p *ClaudeCachePrefix) HasToolChanges() bool {
	return len(p.versions) != 0
}

// LiftAdditionalTools retains versions at their input offsets, while exposing
// only the active declarations to the ordinary history/choice/response mapper.
func (p *ClaudeCachePrefix) LiftAdditionalTools(req map[string]any) (bool, error) {
	input, _ := req["input"].([]any)
	var kept []any
	base, _ := req["tools"].([]any)
	var active []any
	type declaration struct {
		index, version int
		kind           string
		namespace      ResponsesNamespaceName
	}
	latest := map[string]declaration{}
	custom := ResponsesClientToolMapping{CustomTools: map[string]bool{}}
	add := func(raw any, name string, definition map[string]any, ns ResponsesNamespaceName, at int) error {
		if name == "" {
			active = append(active, raw)
			return nil
		}
		data, err := json.Marshal(definition)
		if err != nil {
			return err
		}
		var src ResponsesTool
		if err := json.Unmarshal(data, &src); err != nil {
			return err
		}
		src.Name = name
		kind := src.Type
		switch src.Type {
		case "custom":
			src.Parameters = json.RawMessage(customToolInputSchema)
			custom.CustomTools[name] = true
		case "local_shell":
			src.Type, src.Parameters = "function", json.RawMessage(localShellToolParameters)
			if strings.TrimSpace(src.Description) == "" {
				src.Description = "Run a local shell command."
			}
		}
		tool := convertResponsesToAnthropicTools([]ResponsesTool{src})[0]
		tool.CacheControl = claudeMarker(gjson.ParseBytes(data))
		idx := len(active)
		if prev, exists := latest[name]; exists {
			old := &p.versions[prev.version]
			// A flat name collision between two different identities cannot
			// be restored unambiguously by the client-tool mapper.
			if prev.namespace != ns || (prev.kind != kind && (old.at == at || kind == "local_shell" || prev.kind == "local_shell")) {
				return fmt.Errorf("conflicting Claude tool identities for %q", name)
			}
			idx = prev.index
			active[idx] = raw
			if prev.kind == kind && old.tool.Description == tool.Description && bytes.Equal(old.tool.InputSchema, tool.InputSchema) {
				if old.tool.CacheControl == nil {
					old.tool.CacheControl = tool.CacheControl
				}
				return nil
			}
		} else {
			active = append(active, raw)
		}
		latest[name] = declaration{index: idx, version: len(p.versions), kind: kind, namespace: ns}
		p.versions = append(p.versions, claudeToolVersion{at: at, tool: tool})
		return nil
	}
	batch := func(tools []any, at int) error {
		for _, raw := range tools {
			t, _ := raw.(map[string]any)
			if shorthand, ok := raw.(string); ok {
				t = map[string]any{"type": "custom", "name": shorthand}
				raw = t
			}
			name := strings.TrimSpace(stringValue(t["name"]))
			switch stringValue(t["type"]) {
			case "namespace":
				for _, v := range namespaceChildren(t) {
					child, _ := v.(map[string]any)
					sub := strings.TrimSpace(stringValue(child["name"]))
					if name == "" || sub == "" || stringValue(child["type"]) != "function" {
						continue
					}
					one := copyClientTool(t)
					one["tools"] = []any{child}
					delete(one, "children")
					ns := ResponsesNamespaceName{Namespace: name, Name: sub}
					if err := add(one, flattenNamespaceToolName(name, sub), child, ns, at); err != nil {
						return err
					}
				}
			case "function", "custom", "local_shell":
				if name == "" && t["type"] == "local_shell" {
					name = defaultLocalShellToolName
				}
				if err := add(raw, name, t, ResponsesNamespaceName{}, at); err != nil {
					return err
				}
			default:
				active = append(active, raw)
			}
		}
		return nil
	}
	for i, raw := range input {
		item, _ := raw.(map[string]any)
		if strings.TrimSpace(stringValue(item["type"])) != "additional_tools" {
			if kept != nil {
				kept = append(kept, raw)
			}
			continue
		}
		if kept == nil {
			kept = make([]any, 0, len(input))
			kept = append(kept, input[:i]...)
			if err := batch(base, 0); err != nil {
				return false, err
			}
		}
		additional, ok := item["tools"].([]any)
		if !ok {
			return false, fmt.Errorf("additional_tools.tools must be an array")
		}
		if err := batch(additional, len(kept)); err != nil {
			return false, err
		}
	}
	if kept == nil {
		return false, nil
	}
	if len(custom.CustomTools) != 0 {
		if _, err := rewriteClientToolHistory(kept, &custom); err != nil {
			return false, err
		}
	}
	req["input"], req["tools"] = kept, active
	return true, nil
}

func (p *ClaudeCachePrefix) prepare(req *ResponsesRequest, tools []AnthropicTool) {
	p.tools, p.choice = tools, gjson.ParseBytes(req.ToolChoice)
	// The converted content already contains the text. Only inspect the
	// original wire again when it can carry otherwise discarded markers.
	if !bytes.Contains(p.Source, []byte("cache_control")) && !bytes.Contains(p.Source, []byte(`\u`)) {
		p.Source = nil
		return
	}
	root := gjson.ParseBytes(p.Source)
	p.cacheControl = claudeMarker(root)
	for i, t := range root.Get("tools").Array() {
		if i < len(tools) && (t.Get("name").String() == tools[i].Name || t.Get("function.name").String() == tools[i].Name) {
			tools[i].CacheControl = claudeMarker(t)
		}
	}
	if p.Chat {
		input := gjson.ParseBytes(req.Input).Array()
		messages := root.Get("messages").Array()
		for index, m := range messages {
			if m.Get("role").String() == "assistant" {
				// Only accepted replay details emit reasoning items. Reserve
				// their slots without attaching the assistant's text marker.
				for i := len(p.items); i < len(input) && input[i].Get("type").String() == "reasoning"; i++ {
					p.items = append(p.items, gjson.Result{})
				}
				if i := len(p.items); i < len(input) && input[i].Get("role").String() == "assistant" {
					// A thinking-only turn can be followed by another assistant's text.
					if index+1 < len(messages) && messages[index+1].Get("role").String() == "assistant" && m.Get("reasoning_content").String() == "" {
						text, _ := parseAssistantContent(json.RawMessage(m.Get("content").Raw))
						if text == "" {
							continue
						}
					}
					p.items = append(p.items, m)
				}
				n := len(m.Get("tool_calls").Array())
				if n == 0 && m.Get("function_call").IsObject() {
					n = 1
				}
				for j := 0; j < n; j++ {
					p.items = append(p.items, gjson.Result{})
				}
			} else {
				p.items = append(p.items, m)
			}
		}
	} else {
		for _, item := range root.Get("input").Array() {
			if strings.TrimSpace(item.Get("type").String()) == "additional_tools" {
				continue
			}
			p.items = append(p.items, item)
		}
	}
	// The JSON source is no longer needed outside this conversion.
	p.Source = nil
}

// Find the first legal boundary at or after each source position. Consecutive
// user messages may be separated, but parallel tool results must stay together.
func (p *ClaudeCachePrefix) plan(items []ResponsesInputItem) {
	p.turns = make(map[int][]any)
	slots := make([]int, len(items)+1)
	firstCall := make(map[string]int)
	first := len(items)
	user := false
	for i, item := range items {
		switch {
		case item.Role == "system" || item.Role == "developer":
			continue
		case item.Type == "function_call_output":
			user = true
		case item.Role == "user":
			if user {
				slots[i] = i
			}
			user = true
		case item.Role == "assistant" || item.Type == "function_call" || item.Type == "reasoning":
			if user {
				slots[i] = i
			}
			user = false
			if item.Type == "function_call" {
				if _, exists := firstCall[item.Name]; !exists {
					firstCall[item.Name] = i
				}
			}
			// A replay signature binds the prefix that precedes it.
			if item.Type == "reasoning" && strings.HasPrefix(item.EncryptedContent, anthropicThinkingEnvelopePrefix) {
				p.MidSystem = false
			}
		default:
			continue
		}
		first = min(first, i)
	}
	if user {
		slots[len(items)] = len(items)
	}
	midText := p.MidSystem
	for i := len(items) - 1; i > first; i-- {
		if slots[i] == 0 {
			slots[i] = slots[i+1]
		}
		if slots[i] == 0 && (items[i].Role == "system" || items[i].Role == "developer") {
			// A trailing fallback must not leapfrog earlier instructions.
			midText = false
		}
	}
	// Promote a name atomically if an addition cannot be placed before its
	// first use. Never emit a removal for a definition that was not sent.
	pinned := map[string]bool{}
	pinned[p.choice.Get("name").String()] = true
	pinned[p.choice.Get("function.name").String()] = true
	active := map[string]bool{}
	for _, v := range p.versions {
		name := v.tool.Name
		initial := !active[name]
		active[name] = true
		if !p.MidSystem || !p.InlineTools || p.choice.String() == "required" ||
			p.choice.String() == "none" || p.choice.Get("type").String() == "none" ||
			v.at > len(items) || v.at > first && slots[v.at] == 0 {
			pinned[name] = true
			continue
		}
		if call, ok := firstCall[name]; initial && ok && v.at > first && call < slots[v.at] {
			pinned[name] = true
		}
	}
	base := map[string]AnthropicTool{}
	declared := map[string]bool{}
	next := 0
	for i := 0; i <= len(items); i++ {
		for next < len(p.versions) && p.versions[next].at == i {
			tool := p.versions[next].tool
			next++
			if pinned[tool.Name] || i <= first {
				base[tool.Name] = tool
				declared[tool.Name] = true
				continue
			}
			at := slots[i]
			if declared[tool.Name] {
				p.turns[at] = append(p.turns[at], map[string]any{
					"type": "tool_removal", "tool": map[string]string{"type": "tool_reference", "name": tool.Name},
				})
			}
			block := map[string]any{"type": "tool_addition"}
			if tool.CacheControl != nil {
				block["cache_control"] = tool.CacheControl
				tool.CacheControl = nil
			}
			block["tool"] = map[string]any{"type": "tool_definition", "definition": tool}
			p.turns[at] = append(p.turns[at], block)
			declared[tool.Name], p.UsedTools = true, true
		}
		if i == len(items) || (items[i].Role != "system" && items[i].Role != "developer") {
			continue
		}
		blocks := p.systemText(i, items[i])
		if !midText || i <= first || slots[i] == 0 {
			p.system = append(p.system, blocks...)
		} else {
			for _, block := range blocks {
				p.turns[slots[i]] = append(p.turns[slots[i]], block)
			}
		}
	}
	p.top = nil
	for _, tool := range p.tools {
		if original, ok := base[tool.Name]; ok {
			p.top = append(p.top, original)
		} else if !active[tool.Name] {
			p.top = append(p.top, tool)
		}
	}
}

func (p *ClaudeCachePrefix) insert(messages []AnthropicMessage, at int) []AnthropicMessage {
	if len(p.turns[at]) == 0 {
		return messages
	}
	raw, _ := json.Marshal(p.turns[at])
	p.UsedSystem = true
	return append(messages, AnthropicMessage{Role: "system", Content: raw})
}

func (p *ClaudeCachePrefix) validPlacement(messages []AnthropicMessage) bool {
	for i, m := range messages {
		if m.Role == "system" && (i == 0 || messages[i-1].Role != "user") {
			return false
		}
	}
	return true
}

func (p *ClaudeCachePrefix) topLevelTools(tools []AnthropicTool) []AnthropicTool {
	if p.top != nil || p.UsedTools {
		tools = p.top
	}
	// Only the two beta requirements are needed during upstream streaming.
	*p = ClaudeCachePrefix{UsedSystem: p.UsedSystem, UsedTools: p.UsedTools}
	return tools
}

func (p *ClaudeCachePrefix) sourceItem(i int) gjson.Result {
	if i < len(p.items) {
		return p.items[i]
	}
	return gjson.Result{}
}

func (p *ClaudeCachePrefix) systemText(i int, item ResponsesInputItem) []AnthropicContentBlock {
	src := p.sourceItem(i)
	content := gjson.ParseBytes(item.Content)
	if p.Chat && src.Get("role").String() == item.Role {
		// The Chat bridge does not carry per-part cache_control fields.
		content = src.Get("content")
	}
	var blocks []AnthropicContentBlock
	if content.Type == gjson.String && strings.TrimSpace(content.String()) != "" {
		blocks = append(blocks, AnthropicContentBlock{Type: "text", Text: content.String()})
	}
	for _, part := range content.Array() {
		switch part.Get("type").String() {
		case "input_text", "output_text", "text":
			text := part.Get("text")
			if text.Type == gjson.String && strings.TrimSpace(text.String()) != "" {
				blocks = append(blocks, AnthropicContentBlock{Type: "text", Text: text.String(), CacheControl: claudeMarker(part)})
			} else if n := len(blocks); n > 0 && blocks[n-1].CacheControl == nil {
				blocks[n-1].CacheControl = claudeMarker(part)
			}
		}
	}
	if len(blocks) == 0 {
		return nil
	}
	if last := &blocks[len(blocks)-1]; last.CacheControl == nil {
		last.CacheControl = claudeMarker(src)
	}
	return blocks
}

func (p *ClaudeCachePrefix) markMessage(i int, msg *AnthropicMessage) {
	src := p.sourceItem(i)
	if !strings.Contains(src.Raw, "cache_control") && !strings.Contains(src.Raw, `\u`) {
		return
	}
	blocks := parseContentBlocks(msg.Content)
	if len(blocks) == 0 {
		return
	}
	parts := src.Get("content")
	if !parts.IsArray() {
		parts = src.Get("output")
	}
	idx := 0
	for _, part := range parts.Array() {
		if marker := claudeMarker(part); marker != nil && idx < len(blocks) {
			blocks[idx].CacheControl = marker
		}
		switch part.Get("type").String() {
		case "text", "input_text", "output_text", "input_image", "input_file", "image_url", "file":
			idx++
		}
	}
	if last := &blocks[len(blocks)-1]; last.CacheControl == nil {
		last.CacheControl = claudeMarker(src)
	}
	*msg = anthropicMessageFromBlocks(msg.Role, blocks)
}
