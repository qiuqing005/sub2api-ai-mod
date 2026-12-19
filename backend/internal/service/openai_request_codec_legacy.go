//go:build !goexperiment.jsonv2

package service

import "context"

const segmentCodecAvailable = false

func decodeOpenAIHTTPHistory(body []byte) (map[string]any, error) {
	return getOpenAIRequestBodyMap(nil, body)
}

func canReuseOpenAIJSONWire([]byte) bool { return false }

func prepareOpenAISegmentCandidate(context.Context, []byte, bool, bool) (map[string]any, bool, error) {
	return nil, false, nil
}

func decodeOpenAIHistoryFields(_ context.Context, body []byte, _, _ bool) (map[string]any, error) {
	return decodeOpenAIHTTPHistory(body)
}

func (*openAIRequestView) segmentCacheableBodyWithBudget(context.Context, map[string]any) (*segmentedOpenAIBody, error) {
	return nil, nil
}

func materializeHistoryText(map[string]any) error                             { return nil }
func materializeHistoryForRequest(context.Context, map[string]any, int) error { return nil }

func marshalSegmentJSON(context.Context, map[string]any) ([]byte, error) {
	return nil, errSegmentWireChanged
}

func decodeOpenAIRequestMap(body []byte, dst *map[string]any) error {
	return decodeOpenAIJSONUseNumber(body, dst)
}

func marshalOpenAIRequestBody(v map[string]any, _ int) ([]byte, error) {
	return marshalOpenAIUpstreamJSON(v)
}
