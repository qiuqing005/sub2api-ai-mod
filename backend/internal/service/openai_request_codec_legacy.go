//go:build !goexperiment.jsonv2

package service

func decodeOpenAIHTTPHistory(body []byte) (map[string]any, error) {
	return getOpenAIRequestBodyMap(nil, body)
}

func canReuseOpenAIJSONWire([]byte) bool { return false }

func decodeOpenAIHTTPHistoryForSegments(body []byte, _ bool) (map[string]any, error) {
	return decodeOpenAIHTTPHistory(body)
}

func decodeOpenAIRequestMap(body []byte, dst *map[string]any) error {
	return decodeOpenAIJSONUseNumber(body, dst)
}

func marshalOpenAIRequestBody(v map[string]any, _ int) ([]byte, error) {
	return marshalOpenAIUpstreamJSON(v)
}
