//go:build goexperiment.jsonv2

package service

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"strings"
	"unicode/utf8"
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
	return decodeOpenAIHistoryFields(body, false, false)
}

// Use a single strict decode to validate the wire and collect the tree. A nil
// tree requests the original compatibility decoder (including v1 duplicate
// name and invalid Unicode handling). Never publish a partial strict decode.
func decodeOpenAISegmentCandidate(body []byte, tools bool) (map[string]any, bool) {
	decoded, err := decodeOpenAIHistoryFields(body, true, tools)
	if err != nil {
		return nil, false
	}
	if plainResponsesText(decoded) || (tools && plainResponsesTools(decoded)) {
		return decoded, true
	}
	if materializeHistoryText(decoded) != nil {
		return nil, false
	}
	return decoded, false
}

func decodeOpenAIHistoryFields(body []byte, segmented, tools bool) (map[string]any, error) {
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
	restore := func(item map[string]any, key string) error {
		value, ok := item[key].(borrowedHistoryText)
		if !ok {
			return nil
		}
		text := value.quoted[1 : len(value.quoted)-1]
		if bytes.IndexByte(text, '\\') >= 0 {
			var err error
			text, err = unquoteToolOutput(value.quoted)
			if err != nil {
				return err
			}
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
	if len(quoted) < nativeJSONMin || !nativeCoreEnabled() {
		return jsontext.AppendUnquote(nil, quoted)
	}
	// AppendUnquote reserves len(quoted), including both quotes, on fallback.
	out := make([]byte, len(quoted)-2, len(quoted))
	if n, ok := nativeUnquote(quoted, out); ok && n >= 0 && n <= len(out) {
		nativeDecodeHits.Add(1)
		return out[:n], nil
	}
	nativeDecodeFallbacks.Add(1)
	// Discard any partial result and reuse only its capacity.
	return jsontext.AppendUnquote(out[:0], quoted)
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
