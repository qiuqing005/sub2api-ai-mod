package httputil

import (
	"context"
	"net/http"
)

type decodedRequestBodyLimitKey struct{}

// WithDecodedRequestBodyLimit carries the ingress limit through prereads and
// decompression. Inner routes may tighten an existing limit, never loosen it.
// The wire body must still be bounded with http.MaxBytesReader/MaxBytesHandler.
func WithDecodedRequestBodyLimit(req *http.Request, maxBytes int64) *http.Request {
	if req == nil || maxBytes <= 0 {
		return req
	}
	limit := decodedRequestBodyLimit(req, maxBytes)
	return req.WithContext(context.WithValue(req.Context(), decodedRequestBodyLimitKey{}, limit))
}

func decodedRequestBodyLimit(req *http.Request, requested int64) int64 {
	if req != nil {
		if limit, ok := req.Context().Value(decodedRequestBodyLimitKey{}).(int64); ok &&
			limit > 0 && (requested <= 0 || limit < requested) {
			return limit
		}
	}
	return max(requested, 0)
}
