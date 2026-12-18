package service

import (
	"bytes"
	"encoding/json"
)

// The envelope and replay items may overlap. Assemble them directly in the
// final payload's buffer, without writing to any shared backing array.
func marshalOpenAIWSReplayPayload(prefix, suffix []byte, items []json.RawMessage) ([]byte, error) {
	size := 2 + max(len(items)-1, 0)
	for _, item := range items {
		if item == nil {
			size += len("null")
		} else {
			size += len(item)
		}
	}
	// For tiny arrays the escape pre-scan and streaming encoder cost more
	// than a bounded temporary. Still splice into one exact-size envelope.
	if size <= 256 {
		raw, err := json.Marshal(items)
		if err != nil {
			return nil, err
		}
		out := make([]byte, 0, len(prefix)+len(raw)+len(suffix))
		out = append(out, prefix...)
		out = append(out, raw...)
		return append(out, suffix...), nil
	}
	escapeGrowth := 0
	for _, item := range items {
		escapeGrowth += openAIWSReplayEscapeGrowth(item)
	}
	size += len(prefix) + escapeGrowth
	var out bytes.Buffer
	out.Grow(size + max(len(suffix), openAIWSReplayWriterSlack(size)))
	out.Write(prefix)
	if err := writeOpenAIWSReplayArray(&out, items, escapeGrowth > 0); err != nil {
		return nil, err
	}
	out.Write(suffix)
	return out.Bytes(), nil
}

func openAIWSReplayEscapeGrowth(raw []byte) int {
	// Each escaped character takes six bytes instead of one (HTML) or three (JS).
	html := bytes.Count(raw, []byte("<")) + bytes.Count(raw, []byte(">")) + bytes.Count(raw, []byte("&"))
	js := bytes.Count(raw, []byte("\u2028")) + bytes.Count(raw, []byte("\u2029"))
	return 5*html + 3*js
}
