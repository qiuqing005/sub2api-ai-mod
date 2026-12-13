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
	return decodeOpenAIHTTPHistoryForSegments(body, false)
}

func decodeOpenAIHTTPHistoryForSegments(body []byte, tools bool) (map[string]any, error) {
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
			if pos >= 0 && pos < len(field)-1 && isOpenAIHistoryTextPath(string(dec.StackPointer())) {
				data := field[pos+1 : len(field)-1]
				if len(data) >= 4096 && bytes.IndexByte(data, '\\') < 0 && utf8.Valid(data) {
					*dst = openAIWSPayloadStringView(data)
					return nil
				}
				// Keep a single owned decode for the normal compatibility passes.
				// The original quoted bytes remain untouched for wire replay.
				if tools && len(data) >= 4096 && strings.HasSuffix(string(dec.StackPointer()), "/output") {
					if text, err := jsontext.AppendUnquote(nil, field[pos:]); err == nil {
						*dst = openAIWSPayloadStringView(text)
						return nil
					}
				}
			}
		}
		*dst = tok.String()
		return nil
	})
	var decoded map[string]any
	err := jsonv2.Unmarshal(body, &decoded, json.DefaultOptionsV1(), jsonv2.WithUnmarshalers(jsonv2.JoinUnmarshalers(history, openAINumberDecoder)))
	return decoded, err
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
