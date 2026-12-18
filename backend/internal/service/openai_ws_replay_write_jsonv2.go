//go:build goexperiment.jsonv2

package service

import (
	"bytes"
	"encoding/json"
	jsonv2 "encoding/json/v2"
)

func openAIWSReplayWriterSlack(size int) int {
	// Go 1.27's jsontext encoder grows a bytes.Buffer on flush if it has
	// less than 25% of its length free, even after the final value.
	return size / 4
}

func writeOpenAIWSReplayArray(dst *bytes.Buffer, items []json.RawMessage, _ bool) error {
	// MarshalWrite appends directly to a bytes.Buffer with the same options
	// used by encoding/json.Marshal, including its error and depth handling.
	return jsonv2.MarshalWrite(dst, items, json.DefaultOptionsV1())
}
