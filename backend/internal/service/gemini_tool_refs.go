package service

import (
	"bytes"
	"encoding/json"
	"slices"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/Wei-Shaw/sub2api/internal/pkg/toolschema"
)

// The Anthropic bridge flattens root unions before the provider cleaner runs.
// Resolve referenced object branches while the original document still exists.
func geminiResponsesToAnthropic(req *apicompat.ResponsesRequest) (*apicompat.AnthropicRequest, error) {
	adapted := *req
	cloned := false
	for i, tool := range req.Tools {
		if !bytes.Contains(tool.Parameters, []byte(`"$ref"`)) {
			continue
		}
		var schema map[string]any
		dec := json.NewDecoder(bytes.NewReader(tool.Parameters))
		dec.UseNumber()
		if dec.Decode(&schema) != nil || schema == nil {
			continue
		}
		if schema["oneOf"] == nil && schema["anyOf"] == nil && schema["allOf"] == nil && schema["$ref"] == nil {
			continue
		}
		body, err := json.Marshal(toolschema.ExpandLocalRefs(schema))
		if err != nil {
			return nil, err
		}
		if !cloned {
			adapted.Tools = slices.Clone(req.Tools)
			cloned = true
		}
		adapted.Tools[i].Parameters = body
	}
	return apicompat.ResponsesToAnthropicRequest(&adapted)
}
