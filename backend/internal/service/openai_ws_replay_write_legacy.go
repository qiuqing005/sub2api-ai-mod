//go:build !goexperiment.jsonv2

package service

import (
	"bytes"
	"encoding/json"
	"reflect"
)

func openAIWSReplayWriterSlack(int) int { return 0 }

func writeOpenAIWSReplayArray(dst *bytes.Buffer, items []json.RawMessage, escape bool) error {
	dst.WriteByte('[')
	for i, item := range items {
		if i > 0 {
			dst.WriteByte(',')
		}
		if item == nil {
			dst.WriteString("null")
			continue
		}
		// Compact validates each RawMessage separately and writes directly
		// into dst. Validating only the array would accept fragments like 1,2.
		start := dst.Len()
		if err := json.Compact(dst, item); err != nil {
			return &json.MarshalerError{Type: reflect.TypeFor[json.RawMessage](), Err: err}
		}
		if !escape || openAIWSReplayEscapeGrowth(item) == 0 {
			continue
		}
		// Already compact items can be escaped straight from their immutable
		// source. Only a pretty-printed item requiring escapes needs scratch.
		if dst.Len()-start != len(item) {
			item = bytes.Clone(dst.Bytes()[start:])
		}
		dst.Truncate(start)
		json.HTMLEscape(dst, item)
	}
	dst.WriteByte(']')
	return nil
}
