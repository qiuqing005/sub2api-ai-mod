//go:build goexperiment.jsonv2

package service

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"io"
	"strings"
	"unicode/utf8"

	"github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
)

// ReadValue returns the original numeric spelling, including large integers and exponents.
var openAINumberDecoder = jsonv2.UnmarshalFromFunc(func(dec *jsontext.Decoder, dst *any) error {
	if dec.PeekKind() != '0' {
		return errors.ErrUnsupported
	}
	n, err := dec.ReadValue()
	if err == nil {
		*dst = json.Number(string(n))
	}
	return err
})

var openAIRequestNumbers = jsonv2.WithUnmarshalers(openAINumberDecoder)

func decodeOpenAIRequestMap(body []byte, dst *map[string]any) error {
	if len(body) < largeOpenAIRequestBytes {
		return decodeOpenAIJSONUseNumber(body, dst)
	}
	return jsonv2.Unmarshal(body, dst, json.DefaultOptionsV1(), openAIRequestNumbers)
}

// Only Forward's synchronous HTTP attempt borrows values from its immutable
// input. Model names, metadata, and small strings that may escape stay owned.
func decodeOpenAIHTTPHistory(body []byte) (map[string]any, error) {
	return decodeOpenAIHistoryFields(nil, body, false, false)
}

func decodeOpenAISegmentCandidate(body []byte, tools bool) (map[string]any, bool) {
	decoded, eligible, _ := prepareOpenAISegmentCandidate(context.Background(), body, tools, false)
	return decoded, eligible
}

// Use a single strict decode to validate the wire and collect the tree. A nil
// tree requests the original compatibility decoder (including v1 duplicate
// name and invalid Unicode handling). Never publish a partial strict decode.
func prepareOpenAISegmentCandidate(ctx context.Context, body []byte, tools, prefix bool) (map[string]any, bool, error) {
	decoded, err := decodeOpenAIHistoryFields(ctx, body, true, tools)
	if err != nil {
		if errors.Is(err, httputil.ErrRequestBodyMemoryBudget) {
			return nil, false, err
		}
		return nil, false, nil
	}
	eligible := plainResponsesText(decoded) || (tools && plainResponsesTools(decoded))
	if prefix && eligible {
		first := decoded["input"].([]any)[0].(map[string]any)
		eligible = first["role"] == "user"
	}
	if !eligible {
		if err := materializeHistoryForRequest(ctx, decoded, len(body)); err != nil {
			return nil, false, err
		}
	}
	return decoded, eligible, nil
}

func decodeOpenAIHistoryFields(ctx context.Context, body []byte, segmented, tools bool) (map[string]any, error) {
	history := jsonv2.UnmarshalFromFunc(func(dec *jsontext.Decoder, dst *any) error {
		if dec.PeekKind() != '"' {
			return errors.ErrUnsupported
		}
		start := dec.InputOffset()
		tok, err := dec.ReadToken()
		if err != nil {
			return err
		}
		if end := dec.InputOffset(); end-start >= 4096 && end <= int64(len(body)) {
			field := body[start:end]
			pos := bytes.IndexByte(field, '"')
			path := string(dec.StackPointer())
			if pos >= 0 && pos < len(field)-1 && isOpenAIHistoryTextPath(path) {
				data := field[pos+1 : len(field)-1]
				if len(data) >= 4096 && segmented && canBorrowHistoryText(dec, path, tools) {
					*dst = borrowedHistoryText{quoted: field[pos:len(field):len(field)]}
					return nil
				}
				if len(data) >= 4096 && bytes.IndexByte(data, '\\') < 0 && utf8.Valid(data) {
					*dst = openAIWSPayloadStringView(data)
					return nil
				}
				if len(data) >= 4096 && ctx != nil {
					text, err := expandSegmentHistory(ctx, field[pos:], len(body), segmented)
					*dst = text
					return err
				}
			}
		}
		*dst = tok.String()
		return nil
	})
	var decoded map[string]any
	options := jsonv2.WithUnmarshalers(jsonv2.JoinUnmarshalers(history, openAINumberDecoder))
	if segmented {
		// The target only contains maps, slices, JSON numbers and scalars.
		// Strict v2 defaults also enforce EOF, UTF-8 and unique object names.
		err := jsonv2.Unmarshal(body, &decoded, options)
		return decoded, err
	}
	err := jsonv2.Unmarshal(body, &decoded, json.DefaultOptionsV1(), options)
	return decoded, err
}

func canBorrowHistoryText(dec *jsontext.Decoder, path string, tools bool) bool {
	// A JSON Pointer alone cannot distinguish an array index from a numeric
	// object key. Keep this in sync with the bounded walk below.
	if kind, _ := dec.StackIndex(2); kind != '[' {
		return false
	}
	switch dec.StackDepth() {
	case 3:
		return strings.HasSuffix(path, "/content") || (tools && strings.HasSuffix(path, "/output"))
	case 5:
		kind, _ := dec.StackIndex(4)
		return kind == '[' && strings.HasSuffix(path, "/text")
	}
	return false
}

func materializeHistoryText(decoded map[string]any) error {
	return materializeHistoryForRequest(context.Background(), decoded, 0)
}

func expandSegmentHistory(ctx context.Context, quoted []byte, requestBytes int, strict bool) (string, error) {
	// Both the native decoder and AppendUnquote can use this exact allocation.
	// The string view keeps the entire backing store alive, even for short text.
	capacity := len(quoted)
	if !strict && !utf8.Valid(quoted) {
		// A v1 decoder replaces each invalid byte with a three-byte U+FFFD.
		for remaining := quoted; len(remaining) > 0; {
			r, n := utf8.DecodeRune(remaining)
			if r == utf8.RuneError && n == 1 {
				capacity += 2
			}
			remaining = remaining[n:]
		}
	}
	if err := httputil.ReserveRequestBodyMemory(ctx, int64(capacity)); err != nil {
		return "", err
	}
	dst := make([]byte, 0, capacity)
	if !strict {
		// ReadToken already validated the syntax. Like Token.String, keep the
		// replacement text on invalid Unicode instead of decoding a second copy.
		text, _ := jsontext.AppendUnquote(dst, quoted)
		return openAIWSPayloadStringView(text), nil
	}
	text, err := unquoteCodexHistory(dst, quoted, max(requestBytes, len(quoted)))
	if err != nil {
		httputil.ReleaseRequestBodyMemory(ctx, int64(capacity))
		return "", err
	}
	return openAIWSPayloadStringView(text), nil
}

func materializeHistoryForRequest(ctx context.Context, decoded map[string]any, requestBytes int) error {
	restore := func(item map[string]any, key string) error {
		value, ok := item[key].(borrowedHistoryText)
		if !ok {
			return nil
		}
		text := value.quoted[1 : len(value.quoted)-1]
		if bytes.IndexByte(text, '\\') >= 0 {
			expanded, err := expandSegmentHistory(ctx, value.quoted, requestBytes, true)
			if err != nil {
				return err
			}
			item[key] = expanded
			return nil
		}
		item[key] = openAIWSPayloadStringView(text)
		return nil
	}
	items, _ := decoded["input"].([]any)
	for _, raw := range items {
		item, _ := raw.(map[string]any)
		if err := restore(item, "output"); err != nil {
			return err
		}
		if err := restore(item, "content"); err != nil {
			return err
		}
		parts, _ := item["content"].([]any)
		for _, part := range parts {
			p, _ := part.(map[string]any)
			if err := restore(p, "text"); err != nil {
				return err
			}
		}
	}
	return nil
}

func unquoteToolOutput(quoted []byte) ([]byte, error) {
	return unquoteCodexHistory(nil, quoted, len(quoted))
}

func isOpenAIHistoryTextPath(path string) bool {
	rest, ok := strings.CutPrefix(path, "/input/")
	if !ok {
		return false
	}
	index, field, ok := strings.Cut(rest, "/")
	if !ok || !isJSONArrayIndex(index) {
		return false
	}
	switch field {
	case "content", "arguments", "output":
		return true
	}
	rest, ok = strings.CutPrefix(field, "content/")
	index, field, nested := strings.Cut(rest, "/")
	return ok && nested && isJSONArrayIndex(index) && field == "text"
}

func isJSONArrayIndex(index string) bool {
	return index != "" && strings.Trim(index, "0123456789") == ""
}

func canReuseOpenAIJSONWire(body []byte) bool { return jsontext.Value(body).IsValid() }

// Keep a small envelope during sizing. Larger envelopes are replayed into
// the admitted output itself, never grown into a second full-size buffer.
type segmentJSONBuffer struct {
	data []byte
	n    int
}

func (w *segmentJSONBuffer) Write(p []byte) (int, error) {
	if w.n < len(w.data) {
		copy(w.data[w.n:], p)
	}
	w.n += len(p)
	return len(p), nil
}

// MarshalWrite buffers an entire string token before calling Write. Replace
// large values with empty strings at encoder-reported offsets, then quote
// them in bounded pieces with exactly the upstream escaping options.
func marshalSegmentJSON(ctx context.Context, decoded map[string]any) (out []byte, err error) {
	type slot struct {
		end  int
		text string
	}
	var slots []slot
	record := jsonv2.MarshalToFunc(func(enc *jsontext.Encoder, text string) error {
		if len(text) < 4096 {
			return errors.ErrUnsupported
		}
		if kind, n := enc.StackIndex(enc.StackDepth()); kind == '{' && n%2 == 0 {
			return errors.ErrUnsupported
		}
		if err := enc.WriteToken(jsontext.String("")); err != nil {
			return err
		}
		slots = append(slots, slot{int(enc.OutputOffset()) - 1, text})
		return nil
	})
	encode := func(w *segmentJSONBuffer) error {
		slots = slots[:0]
		return jsonv2.MarshalWrite(w, decoded, json.DefaultOptionsV1(), jsontext.EscapeForHTML(false), jsonv2.WithMarshalers(record))
	}
	envelope := segmentJSONBuffer{data: make([]byte, 4096)}
	if err := encode(&envelope); err != nil {
		return nil, err
	}
	var chunk bytes.Buffer
	quote := func(w *segmentJSONBuffer, text string) error {
		for len(text) > 0 {
			n := min(len(text), 4096)
			for n < len(text) && n > 0 && !utf8.RuneStart(text[n]) {
				n--
			}
			if n == 0 {
				n = 4096 // invalid UTF-8: let the v1 encoder replace it
			}
			chunk.Reset()
			if err := jsonv2.MarshalWrite(&chunk, text[:n], json.DefaultOptionsV1(), jsontext.EscapeForHTML(false)); err != nil {
				return err
			}
			_, _ = w.Write(chunk.Bytes()[1 : chunk.Len()-1])
			text = text[n:]
		}
		return nil
	}
	var extra segmentJSONBuffer
	for _, s := range slots {
		if err := quote(&extra, s.text); err != nil {
			return nil, err
		}
	}
	size := envelope.n + extra.n
	if err := httputil.ReserveRequestBodyMemory(ctx, int64(size)); err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			httputil.ReleaseRequestBodyMemory(ctx, int64(size))
		}
	}()
	out = make([]byte, size)
	// The unread envelope always fits after the expanded prefix. copy handles
	// overlap, so no second reservation or transient growth is needed.
	if envelope.n > len(envelope.data) {
		full := segmentJSONBuffer{data: out[extra.n:]}
		if err := encode(&full); err != nil {
			return nil, err
		}
		if full.n != envelope.n {
			return nil, io.ErrShortBuffer
		}
		envelope = full
	}
	dst := segmentJSONBuffer{data: out}
	start := 0
	for _, s := range slots {
		if s.end <= start || s.end >= envelope.n || string(envelope.data[s.end-1:s.end+1]) != `""` {
			return nil, errSegmentWireChanged
		}
		_, _ = dst.Write(envelope.data[start:s.end])
		if err := quote(&dst, s.text); err != nil {
			return nil, err
		}
		start = s.end
	}
	_, _ = dst.Write(envelope.data[start:envelope.n])
	if dst.n != size {
		return nil, io.ErrShortBuffer
	}
	return out, nil
}

// A transform can discard most of the request. Above the normal allocation
// cap, grow only for text still present in the outgoing history. Counting
// string lengths does not scan the text or re-encode individual messages.
func openAIHistoryBufferHint(v map[string]any, originalSize int) int {
	const base = 16 << 20
	if originalSize <= base {
		return originalSize
	}
	limit := min(originalSize, 128<<20)
	input, _ := v["input"].([]any)
	var textBytes int
	for _, item := range input {
		m, _ := item.(map[string]any)
		switch content := m["content"].(type) {
		case string:
			textBytes += len(content)
		case []any:
			for _, part := range content {
				p, _ := part.(map[string]any)
				text, _ := p["text"].(string)
				textBytes += len(text)
			}
		}
		output, _ := m["output"].(string)
		args, _ := m["arguments"].(string)
		textBytes += len(output) + len(args)
		if textBytes >= limit {
			return limit
		}
	}
	// Allow a little room for the surrounding JSON without trusting a large
	// originalSize after compaction or removal of unsupported fields.
	return min(limit, max(base, textBytes+textBytes/16))
}

func marshalOpenAIRequestBody(v map[string]any, originalSize int) ([]byte, error) {
	if originalSize < largeOpenAIRequestBytes {
		return marshalOpenAIUpstreamJSON(v)
	}
	// A direct *bytes.Buffer makes jsontext reserve 25% extra even on its last
	// flush, doubling a nearly full multi-MiB buffer. Use ordinary chunk writes.
	var out struct{ bytes.Buffer }
	out.Grow(openAIHistoryBufferHint(v, originalSize) + 4096)
	err := jsonv2.MarshalWrite(&out, v, json.DefaultOptionsV1(), jsontext.EscapeForHTML(false))
	if err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}
