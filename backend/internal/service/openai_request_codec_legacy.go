//go:build !goexperiment.jsonv2

package service

const segmentCodecAvailable = false

func decodeOpenAIHTTPHistory(body []byte) (map[string]any, error) {
	return getOpenAIRequestBodyMap(nil, body)
}

func canReuseOpenAIJSONWire([]byte) bool { return false }

func decodeOpenAISegmentCandidate([]byte, bool) (map[string]any, bool) { return nil, false }

func (*openAIRequestView) segmentCacheableBody(map[string]any) *segmentedOpenAIBody { return nil }

func materializeHistoryText(map[string]any) error            { return nil }
func materializeHistoryForRequest(map[string]any, int) error { return nil }

func decodeOpenAIRequestMap(body []byte, dst *map[string]any) error {
	return decodeOpenAIJSONUseNumber(body, dst)
}

func marshalOpenAIRequestBody(v map[string]any, _ int) ([]byte, error) {
	return marshalOpenAIUpstreamJSON(v)
}
