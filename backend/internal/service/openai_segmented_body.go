package service

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"

	"github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/klauspost/compress/zstd"
	"github.com/tidwall/gjson"
)

const (
	segmentMinBytes          = 2 << 20
	segmentMaxEnvelope       = 128 << 10
	segmentToolStandaloneMin = 8 << 20
	// Above the default Zstd window, EncodeAll and ResetContentSize both
	// produce a non-single-segment frame with a content size and CRC.
	segmentZstdWindow = 8 << 20
)

func segmentedResponsesEnabled(account *Account, size int) bool {
	if size < segmentMinBytes || account.Platform != PlatformOpenAI || account.Type != AccountTypeOAuth {
		return false
	}
	if account.IsCodexRequestCompressionEnabled() && extensionEnabled(extCodexZstd) {
		return size >= segmentZstdWindow && extensionEnabled(extSegmentedZstd)
	}
	return extensionEnabled(extSegmentedJSON)
}

// The caller drops the decoded tree after this call. Only the final wire
// belongs to the output scope; late history expansion is temporary.
func marshalSegmentFallback(ctx context.Context, decoded map[string]any, originalSize int) ([]byte, error) {
	historyCtx, release := httputil.WithRequestBodyMemoryScope(ctx)
	defer release()
	if err := materializeHistoryForRequest(historyCtx, decoded, originalSize); err != nil {
		return nil, err
	}
	return marshalSegmentJSON(ctx, decoded)
}

// The model also feeds the routing header. All other routing fields and
// non-envelope edits must go through the normal materializer.
func (v *openAIRequestView) segmentEditsAllowed() bool {
	return v.canSegmentEdits(false)
}

func (v *openAIRequestView) canSegmentEdits(prefix bool) bool {
	if v.patchesDisabled || v.complexEnvelope || (!prefix && v.PromptCacheKey != "") || !v.streamIsTrue || !v.Input.IsArray() ||
		len(v.body)-len(v.Input.Raw) > segmentMaxEnvelope {
		return false
	}
	for _, p := range v.patches {
		if p.delete || (p.path != "store" && p.path != "instructions" && p.path != "model") {
			return false
		}
	}
	return true
}

// This type is private to an HTTP attempt. No raw string, base64, or empty
// placeholder may leak into a materialized request.
type borrowedHistoryText struct{ quoted []byte }

func (borrowedHistoryText) MarshalJSON() ([]byte, error) {
	return nil, errors.New("unresolved segmented history text")
}

func isHistoryString(v any) bool {
	switch v.(type) {
	case string, borrowedHistoryText:
		return true
	}
	return false
}

func plainResponsesText(decoded map[string]any) bool {
	for key := range decoded {
		switch key {
		case "model", "stream", "store", "instructions", "input", "prompt_cache_key":
		default:
			return false
		}
	}
	items, _ := decoded["input"].([]any)
	for _, item := range items {
		message, _ := item.(map[string]any)
		if !plainResponseMessage(message) {
			return false
		}
	}
	return len(items) > 0
}

func plainResponseMessage(message map[string]any) bool {
	if message["role"] != "user" && message["role"] != "assistant" {
		return false
	}
	if typ, ok := message["type"]; ok && typ != "message" {
		return false
	}
	for k := range message {
		if k != "type" && k != "role" && k != "content" {
			return false
		}
	}
	switch content := message["content"].(type) {
	case string, borrowedHistoryText:
	case []any:
		for _, part := range content {
			m, _ := part.(map[string]any)
			if len(m) != 2 || (m["type"] != "input_text" && m["type"] != "output_text") {
				return false
			}
			if !isHistoryString(m["text"]) {
				return false
			}
		}
	default:
		return false
	}
	return true
}

// Only native, fully paired function histories are candidates. The regular
// transform still runs afterwards and vetoes reuse on any non-envelope edit.
func plainResponsesTools(decoded map[string]any) bool {
	for key, value := range decoded {
		switch key {
		case "model", "stream", "store", "instructions", "input", "tools", "prompt_cache_key":
		case "parallel_tool_calls":
			if _, ok := value.(bool); !ok {
				return false
			}
		case "tool_choice":
			if value != "auto" && value != "none" && value != "required" {
				return false
			}
		default:
			return false
		}
	}
	names := make(map[string]bool)
	if raw, exists := decoded["tools"]; exists {
		tools, ok := raw.([]any)
		if !ok || len(tools) == 0 {
			return false
		}
		for _, value := range tools {
			tool, _ := value.(map[string]any)
			name, _ := tool["name"].(string)
			params, _ := tool["parameters"].(map[string]any)
			if tool["type"] != "function" || !segmentFunctionName(name) || names[name] || params["type"] != "object" {
				return false
			}
			for key, v := range tool {
				switch key {
				case "type", "name", "parameters":
				case "description":
					if _, ok := v.(string); !ok {
						return false
					}
				case "strict":
					if _, ok := v.(bool); !ok {
						return false
					}
				default:
					return false
				}
			}
			names[name] = true
		}
	}
	items, _ := decoded["input"].([]any)
	// Retain completed calls in the index to reject reuse of a previous ID.
	pending := make(map[string]bool)
	outstanding := 0
	for _, value := range items {
		item, _ := value.(map[string]any)
		typ, _ := item["type"].(string)
		if typ != "function_call" && typ != "function_call_output" {
			if !plainResponseMessage(item) {
				return false
			}
			continue
		}
		id, _ := item["call_id"].(string)
		if !strings.HasPrefix(id, "fc_") || len(id) <= 3 || len(id) > codexCallIDMaxLength ||
			normalizeCodexCallIDForItemType(typ, id) != id || strings.TrimSpace(id) != id {
			return false
		}
		if typ == "function_call" {
			name, _ := item["name"].(string)
			args, _ := item["arguments"].(string)
			if _, seen := pending[id]; seen || len(item) != 4 || !segmentFunctionName(name) ||
				(len(names) > 0 && !names[name]) || !gjson.Valid(args) || !gjson.Parse(args).IsObject() {
				return false
			}
			pending[id] = true
			outstanding++
		} else {
			if !isHistoryString(item["output"]) || len(item) != 3 || !pending[id] {
				return false
			}
			pending[id] = false
			outstanding--
		}
	}
	return len(items) > 0 && outstanding == 0 && (len(names) > 0 || len(pending) > 0)
}

func segmentFunctionName(name string) bool {
	if len(name) == 0 || len(name) > 64 || aliasOpenAIOAuthReservedToolName(name) != name {
		return false
	}
	for _, r := range name {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-') {
			return false
		}
	}
	return true
}

// Keep only original immutable input/tools slices. WriteTo may send a
// recycled scratch block for small fields, so all other bytes must be owned.
type segmentedOpenAIBody struct {
	source, input  []byte
	parts          [][]byte
	borrow         [][]byte
	owned          int
	denseCapacity  int
	sparseEdits    int
	encodeFallback bool
	model          string
}

var errSegmentWireChanged = errors.New("final request body requires materialization")

func (b *segmentedOpenAIBody) Write(p []byte) (int, error) {
	n := len(p)
	for len(b.borrow) > 0 {
		next := b.borrow[0]
		i := bytes.Index(p, next)
		if i < 0 {
			break
		}
		if !b.copyPart(p[:i]) {
			return 0, errSegmentWireChanged
		}
		b.parts = append(b.parts, next)
		b.borrow = b.borrow[1:]
		p = p[i+len(next):]
	}
	if !b.copyPart(p) {
		return 0, errSegmentWireChanged
	}
	return n, nil
}

func (b *segmentedOpenAIBody) copyPart(p []byte) bool {
	if len(p) > segmentMaxEnvelope-b.owned {
		return false
	}
	if len(p) != 0 {
		b.parts = append(b.parts, bytes.Clone(p))
		b.owned += len(p)
	}
	return true
}

func (v *openAIRequestView) segmentBody() *segmentedOpenAIBody {
	if !v.HasPatches() || !v.segmentEditsAllowed() {
		return nil
	}
	start, length := v.Input.Index, len(v.Input.Raw)
	if start <= 0 || length <= segmentMaxEnvelope || start > len(v.body)-length {
		return nil
	}
	doc := v.patchDocument()
	if doc == nil || doc.Len()-length > segmentMaxEnvelope {
		return nil
	}
	b := &segmentedOpenAIBody{source: v.body, input: v.body[start : start+length]}
	b.borrow = [][]byte{b.input}
	if tools := v.toolsRaw; tools.Exists() {
		i, n := tools.Index, len(tools.Raw)
		if i <= 0 || !tools.IsArray() || i > len(v.body)-n {
			return nil
		}
		raw := v.body[i : i+n]
		if i < start {
			b.borrow = [][]byte{raw, b.input}
		} else {
			b.borrow = append(b.borrow, raw)
		}
	}
	if n, err := doc.WriteTo(b); err != nil || len(b.borrow) != 0 || n != int64(doc.Len()) || n != b.size() {
		return nil
	}
	b.model = doc.Get("model").String()
	if b.model == "" {
		return nil
	}
	v.Model = b.model
	instructions := doc.Get("instructions")
	v.HasInstructions, v.InstructionsRaw = instructions.Exists(), instructions.Raw
	v.patches = nil
	return b
}

func (b *segmentedOpenAIBody) size() int64 {
	var size int64
	for _, part := range b.parts {
		size += int64(len(part))
	}
	return size
}

// A normalized escape can complete a marker across several borrowed ranges.
// Check the joins without copying the history or inspecting stale input.
func (b *segmentedOpenAIBody) hasBridgeMarker() bool {
	const edge = len(openAICompatClaudeCodeTodoGuardLegacyMarker) - 1
	contains := func(p []byte) bool {
		return bytes.Contains(p, []byte(openAICompatClaudeCodeTodoGuardMarker)) ||
			bytes.Contains(p, []byte(openAICompatClaudeCodeTodoGuardLegacyMarker))
	}
	var join [2 * edge]byte
	tail := join[:0]
	for _, part := range b.parts {
		if contains(part) {
			return true
		}
		if b.sparseEdits == 0 {
			continue
		}
		both := append(tail, part[:min(len(part), edge)]...)
		if contains(both) {
			return true
		}
		if len(part) >= edge {
			both = part
		}
		tail = join[:copy(join[:], both[max(0, len(both)-edge):])]
	}
	return false
}

func (b *segmentedOpenAIBody) reader() io.Reader {
	readers := make([]io.Reader, len(b.parts))
	for i, p := range b.parts {
		readers[i] = bytes.NewReader(p)
	}
	return io.MultiReader(readers...)
}

func (b *segmentedOpenAIBody) bytes() []byte {
	out := make([]byte, 0, b.size())
	for _, part := range b.parts {
		out = append(out, part...)
	}
	return out
}

func (b *segmentedOpenAIBody) bind(req *http.Request) bool {
	u, ok := req.Body.(*openAIStreamUpload)
	if !ok || req.Header.Get("Content-Encoding") != "" || len(u.data) != len(b.source) ||
		len(b.source) == 0 || &u.data[0] != &b.source[0] {
		return false
	}
	u.data, u.segments, u.reader = nil, b, b.reader()
	req.ContentLength = b.size()
	req.Header.Del("Content-Length")
	return true
}

var segmentZstdEncoders, segmentFastZstdEncoders sync.Pool

// The encoder reuses its scratch space. Own each block once, without growing
// a contiguous buffer or retaining the request through a pooled encoder.
type zstdWireBlocks struct {
	parts     [][]byte
	blockSize int
}

func (w *zstdWireBlocks) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		i := len(w.parts) - 1
		if i < 0 || len(w.parts[i]) == cap(w.parts[i]) {
			size := w.blockSize
			if size == 0 {
				size = 128 << 10
			}
			if i < 0 {
				size = 16 << 10
			}
			w.parts = append(w.parts, make([]byte, 0, size))
			i++
		}
		block := w.parts[i]
		take := min(len(p), cap(block)-len(block))
		w.parts[i] = append(block, p[:take]...)
		p = p[take:]
	}
	return n, nil
}

func (b *segmentedOpenAIBody) encodeZstd(ctx context.Context) (*segmentedOpenAIBody, error) {
	return b.encodeZstdPolicy(ctx, codexCompressionPolicy{})
}

func (b *segmentedOpenAIBody) encodeZstdPolicy(ctx context.Context, policy codexCompressionPolicy) (*segmentedOpenAIBody, error) {
	if b.size() <= segmentZstdWindow {
		return nil, errors.New("single-segment Zstd frame required")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	pool, level := &segmentZstdEncoders, zstd.SpeedDefault
	if policy.fast {
		pool, level = &segmentFastZstdEncoders, zstd.SpeedFastest
	}
	encoder, _ := pool.Get().(*zstd.Encoder)
	if encoder == nil {
		var err error
		// Low-memory mode slides the entire history once per block for large
		// inputs. Keep the normal window and reuse the encoder between uploads.
		encoder, err = zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1),
			zstd.WithWindowSize(segmentZstdWindow), zstd.WithEncoderLevel(level))
		if err != nil {
			return nil, err
		}
	}
	dst := zstdWireBlocks{blockSize: policy.capacity(128 << 10)}
	encoder.ResetContentSize(&dst, b.size())
	defer func() {
		encoder.Reset(nil)
		pool.Put(encoder)
	}()
	for _, part := range b.parts {
		for len(part) > 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			n := min(len(part), 256<<10)
			if _, err := encoder.Write(part[:n]); err != nil {
				return nil, err
			}
			part = part[n:]
		}
	}
	if err := encoder.Close(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return &segmentedOpenAIBody{parts: dst.parts}, nil
}
