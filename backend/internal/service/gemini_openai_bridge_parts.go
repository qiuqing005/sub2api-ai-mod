package service

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/tidwall/gjson"
)

type geminiBridgePart struct {
	Text    string            `json:"text,omitempty"`
	Thought bool              `json:"thought,omitempty"`
	Call    *geminiBridgeCall `json:"functionCall,omitempty"`
}

type geminiBridgeCall struct {
	ID   string          `json:"id,omitempty"`
	Name string          `json:"name"`
	Args json.RawMessage `json:"args"`
}

func geminiBridgeBufferedParts(message gjson.Result) ([]geminiBridgePart, error) {
	var out []geminiBridgePart
	r := message.Get("reasoning_content")
	if !r.Exists() {
		r = message.Get("reasoning")
	}
	if text := r.String(); text != "" {
		out = append(out, geminiBridgePart{Text: text, Thought: true})
	}
	content := message.Get("content")
	if content.Type == gjson.String && content.String() != "" {
		out = append(out, geminiBridgePart{Text: content.String()})
	}
	for _, p := range content.Array() {
		if p.IsObject() {
			if text := p.Get("text").String(); text != "" {
				out = append(out, geminiBridgePart{Text: text})
			}
		}
	}
	if text := message.Get("refusal").String(); text != "" {
		out = append(out, geminiBridgePart{Text: text})
	}
	for _, f := range message.Get("tool_calls").Array() {
		call, err := bridgeCall(f.Get("id").String(), f.Get("function.name").String(), f.Get("function.arguments").String())
		if err != nil {
			return nil, err
		}
		out = append(out, call)
	}
	return out, nil
}

func bridgeCall(id, name, arguments string) (geminiBridgePart, error) {
	if arguments == "" {
		arguments = "{}"
	}
	if name == "" || !json.Valid([]byte(arguments)) || !gjson.Parse(arguments).IsObject() {
		return geminiBridgePart{}, errors.New("invalid upstream function call")
	}
	return geminiBridgePart{Call: &geminiBridgeCall{ID: id, Name: name, Args: json.RawMessage(arguments)}}, nil
}

type pendingBridgePart struct {
	part     geminiBridgePart
	isCall   bool
	id, name string
	args     strings.Builder
}

// Gemini requires complete object-valued arguments. From the first fragmented
// call onward, retain the ordering of interleaved text and calls until finish.
type geminiBridgeQueue struct {
	parts []*pendingBridgePart
	calls map[int]*pendingBridgePart
	size  int
}

const geminiBridgePendingBytes = 2 << 20
const geminiBridgePendingParts = 8192

func (q *geminiBridgeQueue) accept(d apicompat.ChatDelta, emit func(geminiBridgePart) error) error {
	emitText := func(text *string, thought bool) error {
		if text == nil || *text == "" {
			return nil
		}
		p := geminiBridgePart{Text: *text, Thought: thought}
		if len(q.parts) == 0 {
			return emit(p)
		}
		q.size += len(*text)
		if q.size > geminiBridgePendingBytes || len(q.parts) >= geminiBridgePendingParts {
			return errors.New("pending tool output exceeds bridge limit")
		}
		q.parts = append(q.parts, &pendingBridgePart{part: p})
		return nil
	}
	reasoning := d.ReasoningContent
	if reasoning == nil {
		reasoning = d.Reasoning
	}
	if err := emitText(reasoning, true); err != nil {
		return err
	}
	if err := emitText(d.Content, false); err != nil {
		return err
	}
	if err := emitText(d.Refusal, false); err != nil {
		return err
	}
	for _, call := range d.ToolCalls {
		idx := 0
		if call.Index != nil {
			idx = *call.Index
		}
		if idx < 0 || idx >= 1024 {
			return errors.New("invalid tool index")
		}
		if q.calls == nil {
			q.calls = make(map[int]*pendingBridgePart)
		}
		p := q.calls[idx]
		if p == nil {
			if len(q.parts) >= geminiBridgePendingParts {
				return errors.New("too many queued response parts")
			}
			p = &pendingBridgePart{isCall: true}
			q.parts = append(q.parts, p)
			q.calls[idx] = p
		}
		q.size += len(call.ID) + len(call.Function.Name) + len(call.Function.Arguments)
		if q.size > geminiBridgePendingBytes {
			return errors.New("pending tool output exceeds bridge limit")
		}
		if call.ID != "" {
			if p.id != "" && p.id != call.ID {
				return errors.New("inconsistent tool id")
			}
			p.id = call.ID
		}
		if call.Function.Name != "" {
			if p.name != "" && p.name != call.Function.Name {
				return errors.New("inconsistent tool name")
			}
			p.name = call.Function.Name
		}
		p.args.WriteString(call.Function.Arguments)
	}
	return nil
}

func (q *geminiBridgeQueue) finish(emit func(geminiBridgePart) error) error {
	for _, p := range q.parts {
		if p.isCall {
			v, err := bridgeCall(p.id, p.name, p.args.String())
			if err != nil {
				return err
			}
			p.part = v
		}
	}
	for _, p := range q.parts {
		if err := emit(p.part); err != nil {
			return err
		}
	}
	*q = geminiBridgeQueue{}
	return nil
}

func geminiBridgeFunctions(body []byte) ([]map[string]any, error) {
	var out []map[string]any
	for _, item := range gjson.GetBytes(body, "tools").Array() {
		if len(item.Map()) != 1 || !item.Get("functionDeclarations").IsArray() {
			return nil, errors.New("this Gemini tool requires a native Gemini upstream")
		}
		for _, f := range item.Get("functionDeclarations").Array() {
			name := f.Get("name").String()
			if name == "" {
				return nil, errors.New("function declaration has no name")
			}
			fn := map[string]any{"name": name}
			if d := f.Get("description"); d.Exists() {
				fn["description"] = d.String()
			}
			schema := f.Get("parametersJsonSchema")
			if !schema.Exists() {
				schema = f.Get("parameters")
			}
			if schema.Exists() {
				if !schema.IsObject() {
					return nil, errors.New("invalid function declaration parameters")
				}
				var obj map[string]any
				dec := json.NewDecoder(strings.NewReader(schema.Raw))
				dec.UseNumber()
				if err := dec.Decode(&obj); err != nil {
					return nil, err
				}
				normalizeGeminiSchemaTypes(obj)
				fn["parameters"] = obj
			}
			out = append(out, map[string]any{"type": "function", "function": fn})
		}
	}
	return out, nil
}

func normalizeGeminiSchemaTypes(schema map[string]any) {
	if kind, ok := schema["type"].(string); ok {
		schema["type"] = strings.ToLower(kind)
	}
	if props, ok := schema["properties"].(map[string]any); ok {
		for _, prop := range props {
			if sub, ok := prop.(map[string]any); ok {
				normalizeGeminiSchemaTypes(sub)
			}
		}
	}
	if item, ok := schema["items"].(map[string]any); ok {
		normalizeGeminiSchemaTypes(item)
	}
	for _, key := range []string{"anyOf", "allOf", "oneOf"} {
		if branches, ok := schema[key].([]any); ok {
			for _, b := range branches {
				if sub, ok := b.(map[string]any); ok {
					normalizeGeminiSchemaTypes(sub)
				}
			}
		}
	}
}

func geminiBridgeMessages(body []byte) ([]map[string]any, error) {
	var msgs []map[string]any
	var pending = make(map[string]string)
	seq := 0
	contents := gjson.GetBytes(body, "contents")
	if !contents.IsArray() || len(contents.Array()) == 0 {
		return nil, errors.New("missing Gemini contents")
	}
	var sys []string
	for _, p := range gjson.GetBytes(body, "systemInstruction.parts").Array() {
		if t := p.Get("text"); t.Type == gjson.String {
			sys = append(sys, t.String())
		} else {
			return nil, errors.New("unsupported system instruction part")
		}
	}
	if len(sys) > 0 {
		msgs = append(msgs, map[string]any{"role": "system", "content": strings.Join(sys, "\n")})
	}
	for _, content := range contents.Array() {
		role := content.Get("role").String()
		switch role {
		case "", "user":
			role = "user"
		case "model":
			role = "assistant"
		default:
			return nil, errors.New("unsupported Gemini content role")
		}
		var parts []map[string]any
		var calls []map[string]any
		flush := func() {
			if len(parts) == 0 && len(calls) == 0 {
				return
			}
			m := map[string]any{"role": role}
			if len(parts) == 1 && parts[0]["type"] == "text" {
				m["content"] = parts[0]["text"]
			} else if len(parts) > 0 {
				m["content"] = parts
			}
			if len(calls) > 0 {
				m["tool_calls"] = calls
			}
			msgs = append(msgs, m)
			parts = nil
			calls = nil
		}
		for _, p := range content.Get("parts").Array() {
			switch {
			case p.Get("text").Type == gjson.String:
				parts = append(parts, map[string]any{"type": "text", "text": p.Get("text").String()})
			case p.Get("functionCall").IsObject():
				f := p.Get("functionCall")
				id, name := f.Get("id").String(), f.Get("name").String()
				if role != "assistant" || name == "" {
					return nil, errors.New("invalid Gemini function call")
				}
				if id == "" {
					seq++
					id = fmt.Sprintf("gemini_call_%d", seq)
				}
				if _, found := pending[id]; found {
					return nil, errors.New("duplicate pending function call id")
				}
				args := f.Get("args").Raw
				if args == "" {
					args = "{}"
				}
				if !gjson.Parse(args).IsObject() {
					return nil, errors.New("function arguments must be an object")
				}
				pending[id] = name
				calls = append(calls, map[string]any{"id": id, "type": "function", "function": map[string]any{"name": name, "arguments": args}})
			case p.Get("functionResponse").IsObject():
				flush()
				f := p.Get("functionResponse")
				if role != "user" {
					return nil, errors.New("invalid function result role")
				}
				id, name := f.Get("id").String(), f.Get("name").String()
				if id == "" {
					for k, v := range pending {
						if v == name {
							if id != "" {
								return nil, errors.New("ambiguous Gemini function result; specify its id")
							}
							id = k
						}
					}
				}
				if name == "" || pending[id] != name || !f.Get("response").IsObject() {
					return nil, errors.New("unmatched Gemini function result")
				}
				delete(pending, id)
				msgs = append(msgs, map[string]any{"role": "tool", "tool_call_id": id, "content": f.Get("response").Raw})
			case p.Get("inlineData").IsObject():
				mime, data := p.Get("inlineData.mimeType").String(), p.Get("inlineData.data").String()
				if role != "user" || !strings.HasPrefix(mime, "image/") || data == "" {
					return nil, errors.New("unsupported inline data for this upstream")
				}
				parts = append(parts, map[string]any{"type": "image_url", "image_url": map[string]string{"url": "data:" + mime + ";base64," + data}})
			default:
				return nil, errors.New("unsupported Gemini content part for this upstream")
			}
		}
		flush()
	}
	if len(msgs) == 0 {
		return nil, errors.New("empty Gemini contents")
	}
	return msgs, nil
}
