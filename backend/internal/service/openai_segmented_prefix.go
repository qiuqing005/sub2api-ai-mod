//go:build goexperiment.jsonv2

package service

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"time"
	"unicode/utf8"

	"github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
)

const segmentCodecAvailable = true

type prefixEnvelope struct{ data []byte }

func (e *prefixEnvelope) Write(p []byte) (int, error) {
	if len(p) > segmentMaxEnvelope-len(e.data) {
		return 0, errSegmentWireChanged
	}
	e.data = append(e.data, p...)
	return len(p), nil
}

// A developer insertion used to marshal the entire map. Use that same
// encoder for key ordering, numbers, the prefix and all small fields. Only
// replace null tokens at offsets reported by our typed marshaler, never by
// searching for markers in untrusted input.
func (v *openAIRequestView) segmentCacheableBodyWithBudget(ctx context.Context, decoded map[string]any) (*segmentedOpenAIBody, error) {
	model, _ := decoded["model"].(string)
	items, _ := decoded["input"].([]any)
	if !v.canSegmentEdits(true) || model == "" || len(items) < 2 || decoded["instructions"] != "" {
		return nil, nil
	}
	first, _ := items[0].(map[string]any)
	if first["role"] != "developer" {
		return nil, nil
	}
	// Function arguments are not borrowed slots. A value larger than the
	// envelope would be buffered in full by jsontext before Write rejects it.
	for _, raw := range items {
		item, _ := raw.(map[string]any)
		args, _ := item["arguments"].(string)
		if len(args) > segmentMaxEnvelope {
			return nil, nil
		}
	}
	type slot struct {
		end  int
		text borrowedHistoryText
	}
	var slots []slot
	record := jsonv2.MarshalToFunc(func(enc *jsontext.Encoder, text borrowedHistoryText) error {
		if err := enc.WriteToken(jsontext.Null); err != nil {
			return err
		}
		slots = append(slots, slot{int(enc.OutputOffset()), text})
		return nil
	})
	var envelope prefixEnvelope
	err := jsonv2.MarshalWrite(&envelope, decoded, json.DefaultOptionsV1(), jsontext.EscapeForHTML(false), jsonv2.WithMarshalers(record))
	if err != nil || len(slots) == 0 {
		return nil, nil
	}
	b := &segmentedOpenAIBody{source: v.body, model: model, owned: len(envelope.data) - 4*len(slots)}
	start := 0
	for _, s := range slots {
		if s.end < start+4 || s.end > len(envelope.data) || string(envelope.data[s.end-4:s.end]) != "null" {
			return nil, nil
		}
		b.parts = append(b.parts, envelope.data[start:s.end-4])
		if err := b.appendHistoryWire(ctx, s.text); err != nil {
			if err == errSegmentWireChanged {
				return nil, nil
			}
			return nil, err
		}
		start = s.end
	}
	b.parts = append(b.parts, envelope.data[start:])
	v.Model, v.HasInstructions, v.InstructionsRaw = model, true, `""`
	v.patches = nil
	return b, nil
}

func (v *openAIRequestView) segmentCacheableBody(decoded map[string]any) *segmentedOpenAIBody {
	b, _ := v.segmentCacheableBodyWithBudget(context.Background(), decoded)
	return b
}

// Bound the extra readers across the entire request. Dense JSON transcripts
// use the existing block encoder instead of allocating a reader per escape.
const maxSparseHistoryEdits = 128

func (b *segmentedOpenAIBody) appendHistoryWire(ctx context.Context, t borrowedHistoryText) error {
	q := t.quoted
	if bytes.Contains(q, []byte("\u2028")) || bytes.Contains(q, []byte("\u2029")) {
		return errSegmentWireChanged
	}
	if !bytes.Contains(q, []byte(`\u`)) && !bytes.Contains(q, []byte(`\/`)) {
		b.parts = append(b.parts, q)
		return nil
	}
	if len(q) > segmentMaxEnvelope && b.sparseEdits < maxSparseHistoryEdits {
		if b.appendSparseHistory(q) {
			return nil
		}
	}
	// The block encoder owns a contiguous value even if escapes shrink it.
	// Its attempt scope is discarded on any later envelope/slot miss.
	if err := httputil.ReserveRequestBodyMemory(ctx, int64(len(q))); err != nil {
		return err
	}
	wire := t.cacheableWire(len(b.source))
	if wire == nil {
		return errSegmentWireChanged
	}
	b.parts = append(b.parts, wire)
	b.owned += len(wire)
	b.denseCapacity += cap(wire)
	return nil
}

// Only strict, validated JSON strings reach here. Consume escaped backslashes
// in pairs, and a high surrogate together with its low surrogate. The borrowed
// ranges therefore never split a rune or an escape, regardless of block size.
func (b *segmentedOpenAIBody) appendSparseHistory(q []byte) bool {
	type edit struct {
		start, end int
		wire       []byte
	}
	var edits []edit
	scanned := 0
	for pos := 1; pos < len(q)-1; {
		index := bytes.IndexByte(q[pos:], '\\')
		if index < 0 {
			break
		}
		start := pos + index
		pos = start + 2
		if pos >= len(q) {
			return false
		}
		switch q[start+1] {
		case '/':
		case 'u':
			pos = start + 6
			if pos >= len(q) {
				return false
			}
			if (q[start+2] == 'd' || q[start+2] == 'D') && bytes.IndexByte([]byte("89abAB"), q[start+3]) >= 0 {
				pos += 6
				if pos >= len(q) {
					return false
				}
			}
		default:
			continue
		}
		scanned++
		if scanned+b.sparseEdits > maxSparseHistoryEdits {
			return false
		}
		var quoted [14]byte
		src := append(quoted[:0], '"')
		src = append(src, q[start:pos]...)
		src = append(src, '"')
		var raw [14]byte
		text, err := jsontext.AppendUnquote(raw[:0], src)
		if err != nil || bytes.Equal(text, []byte("\u2028")) || bytes.Equal(text, []byte("\u2029")) {
			return false
		}
		dst, err := jsontext.AppendQuote(quoted[:0], text)
		if err != nil {
			return false
		}
		replacement := dst[1 : len(dst)-1]
		if !bytes.Equal(q[start:pos], replacement) {
			edits = append(edits, edit{start, pos, bytes.Clone(replacement)})
		}
	}
	start := 0
	for _, e := range edits {
		if e.start > start {
			b.parts = append(b.parts, q[start:e.start:e.start])
		}
		b.parts = append(b.parts, e.wire)
		b.owned += len(e.wire)
		start = e.end
	}
	b.parts = append(b.parts, q[start:])
	b.sparseEdits += len(edits)
	return true
}

// Strict decoding has already validated UTF-8 and escapes. The normal
// encoder preserves short escapes, but normalizes escaped slashes and
// Unicode escapes. Re-encode only those values. JS line separators need
// the full encoder's special escaping, so defer to the compatibility path.
func (t borrowedHistoryText) cacheableWire(requestBytes int) []byte {
	q := t.quoted
	// Never hold an entire decoded tool result alongside its re-encoded
	// version. Keep a single contiguous wire value for marker detection.
	const block = 64 << 10
	src := q[1 : len(q)-1]
	wire := make([]byte, 1, len(q))
	wire[0] = '"'
	scratch := make([]byte, 0, min(len(q), block+2))
	var text []byte
	for len(src) > 0 {
		n := len(src)
		if n > block {
			n = block
			for !utf8.RuneStart(src[n]) {
				n--
			}
			// Never split an escape (including a UTF-16 surrogate pair).
			for i := 0; i < n; {
				pos := bytes.IndexByte(src[i:n], '\\')
				if pos < 0 {
					break
				}
				i += pos
				if i+12 > n {
					n = i
					break
				}
				if src[i+1] == 'u' {
					if (src[i+2] == 'd' || src[i+2] == 'D') && bytes.IndexByte([]byte("89abAB"), src[i+3]) >= 0 {
						i += 6
					}
					i += 6
				} else {
					i += 2
				}
			}
		}
		scratch = append(scratch[:0], '"')
		scratch = append(scratch, src[:n]...)
		scratch = append(scratch, '"')
		var err error
		text, err = unquoteCodexHistory(text, scratch, requestBytes)
		if err != nil || bytes.Contains(text, []byte("\u2028")) || bytes.Contains(text, []byte("\u2029")) {
			return nil
		}
		scratch, err = jsontext.AppendQuote(scratch[:0], text)
		if err != nil {
			return nil
		}
		wire = append(wire, scratch[1:len(scratch)-1]...)
		src = src[n:]
	}
	return append(wire, '"')
}

// Bucket by the original body, not the 64 KiB scratch block. Reuse the same
// storage after an inconclusive native decode, discarding any partial output.
func unquoteCodexHistory(dst, quoted []byte, requestBytes int) ([]byte, error) {
	b := codexBucket(int64(requestBytes))
	result, reason := codexRustDisposition(len(quoted))
	var elapsed time.Duration
	if result == codexHit {
		start := time.Now()
		if cap(dst) < len(quoted) {
			dst = make([]byte, 0, len(quoted))
		}
		out := dst[:len(quoted)-2]
		if n, ok := nativeUnquote(quoted, out); ok && n >= 0 && n <= len(out) {
			nativeDecodeHits.Add(1)
			b.record(&b.RustDecode, codexHit, "", time.Since(start), int64(len(quoted)), 0)
			return out[:n], nil
		}
		nativeDecodeFallbacks.Add(1)
		elapsed = time.Since(start)
		result, reason = codexFallback, "native_declined"
	}
	b.record(&b.RustDecode, result, reason, elapsed, 0, 0)
	return jsontext.AppendUnquote(dst[:0], quoted)
}
