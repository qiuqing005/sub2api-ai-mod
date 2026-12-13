package httputil

import (
	"context"
	"net/http"
)

type requestBodyObserverKey struct{}

// WithRequestBodyObserver observes the decoded, immutable request buffer after a
// successful full read. It does not read, copy or modify the request body.
func WithRequestBodyObserver(req *http.Request, observer func([]byte)) *http.Request {
	if req == nil || observer == nil {
		return req
	}
	return req.WithContext(context.WithValue(req.Context(), requestBodyObserverKey{}, observer))
}

func observeRequestBody(req *http.Request, body []byte) bool {
	if observer, ok := req.Context().Value(requestBodyObserverKey{}).(func([]byte)); ok {
		observer(body)
		return true
	}
	return false
}
