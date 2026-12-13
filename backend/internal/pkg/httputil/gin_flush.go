package httputil

import (
	"net/http"

	"github.com/gin-gonic/gin"
)

// FlushGin preserves a transport error through Gin's error-discarding Flush.
// An observing writer with its own FlushError must see the operation first.
func FlushGin(w gin.ResponseWriter) error {
	w.WriteHeaderNow()
	if f, ok := w.(interface{ FlushError() error }); ok {
		return f.FlushError()
	}
	if wrapped, ok := w.(interface{ Unwrap() http.ResponseWriter }); ok {
		return http.NewResponseController(wrapped.Unwrap()).Flush()
	}
	return http.NewResponseController(w).Flush()
}
