//go:build unit

package server

import (
	"bytes"
	"compress/gzip"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestHTTPServerCompressedBodyHonorsStrictestConfiguredLimit(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		name         string
		serverLimit  int64
		gatewayLimit int64
		wantLimit    int64
	}{
		{"server_stricter", 1024, 4096, 1024},
		{"gateway_stricter", 4096, 1024, 1024},
		{"server_uses_gateway_fallback", 0, 1024, 1024},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := ingressTestConfig()
			cfg.Server.MaxRequestBodySize = tc.serverLimit
			cfg.Gateway.MaxBodySize = tc.gatewayLimit
			var wire bytes.Buffer
			writer := gzip.NewWriter(&wire)
			_, err := writer.Write(bytes.Repeat([]byte{'A'}, int(tc.wantLimit)+1))
			require.NoError(t, err)
			require.NoError(t, writer.Close())
			router := gin.New()
			router.Use(middleware.RequestBodyLimit(cfg.Gateway.MaxBodySize))
			router.POST("/", func(c *gin.Context) {
				got, err := httputil.ReadRequestBodyWithPrealloc(c.Request)
				var sizeErr *http.MaxBytesError
				require.ErrorAs(t, err, &sizeErr)
				require.Equal(t, tc.wantLimit, sizeErr.Limit)
				require.Nil(t, got)
				c.Status(http.StatusRequestEntityTooLarge)
			})
			req := httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(wire.Bytes()))
			req.Header.Set("Content-Encoding", "gzip")
			rec := httptest.NewRecorder()
			ProvideHTTPServer(cfg, router).Handler.ServeHTTP(rec, req)
			require.Equal(t, http.StatusRequestEntityTooLarge, rec.Code)
		})
	}
}
