//go:build unit

package routes

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	pkghttputil "github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	servermiddleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/klauspost/compress/zstd"
	"github.com/tidwall/gjson"
)

// This regression exercises registered ingress routes. An invalid
// previous_response_id stops a completely parsed request before any upstream IO.
func TestGPTCompressedIngressPreservesFullBody(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const header = `{"model":"gpt-6-luna","stream":true,"previous_response_id":"msg_review_only","input":"`
	const footer = `"}`
	const parsedMessage = "previous_response_id must be a response.id (resp_*), not a message id"
	for _, size := range []int{40_000_000, 64 << 20, (64 << 20) + 1, 70 << 20} {
		body := []byte(header + strings.Repeat("A", size-len(header)-len(footer)) + footer)
		for _, encoding := range []string{"identity", "gzip", "zstd"} {
			t.Run(fmt.Sprintf("bytes_%d/%s", size, encoding), func(t *testing.T) {
				wire := encodeGPTIngressBody(t, body, encoding)
				var decodedLen int
				var decodedValid bool
				cfg := &config.Config{Gateway: config.GatewayConfig{
					MaxBodySize: 256 << 20, TextMaxBodySize: 32 << 20,
				}}
				router := gin.New()
				router.Use(func(c *gin.Context) {
					c.Next()
					if preread, ok := c.Request.Body.(*pkghttputil.PrereadBody); ok {
						decodedLen = len(preread.Bytes())
						decodedValid = gjson.ValidBytes(preread.Bytes())
					}
				})
				openai := handler.NewOpenAIGatewayHandler(
					&service.OpenAIGatewayService{}, service.NewConcurrencyService(nil),
					&service.BillingCacheService{}, &service.APIKeyService{}, nil,
					nil, nil, nil, cfg,
				)
				RegisterGatewayRoutes(router, &handler.Handlers{
					Gateway: &handler.GatewayHandler{}, OpenAIGateway: openai,
					AsyncImage: handler.NewAsyncImageHandler(nil, nil),
				}, servermiddleware.APIKeyAuthMiddleware(func(c *gin.Context) {
					groupID := int64(1)
					c.Set(string(servermiddleware.ContextKeyAPIKey), &service.APIKey{
						ID: 1, GroupID: &groupID, User: &service.User{ID: 1},
						Group: &service.Group{ID: 1, Platform: service.PlatformOpenAI},
					})
					c.Set(string(servermiddleware.ContextKeyUser), servermiddleware.AuthSubject{UserID: 1, Concurrency: 1})
					c.Next()
				}), nil, nil, nil, nil, nil, cfg)
				req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(wire))
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Content-Encoding", encoding)
				rec := httptest.NewRecorder()
				http.MaxBytesHandler(router, 256<<20).ServeHTTP(rec, req)
				message := gjson.GetBytes(rec.Body.Bytes(), "error.message").String()
				t.Logf("wire=%d decoded=%d expected=%d valid_json=%t status=%d message=%q",
					len(wire), decodedLen, len(body), decodedValid, rec.Code, message)
				if decodedLen != len(body) || !decodedValid {
					t.Errorf("request was silently truncated before GPT handling: got %d bytes, want %d", decodedLen, len(body))
				}
				if rec.Code != http.StatusBadRequest || message != parsedMessage {
					t.Errorf("request did not reach the post-JSON-validation sentinel: status=%d message=%q", rec.Code, message)
				}
			})
		}
	}
}

func TestGPTCompressedIngressOversizeReturns413(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const limit = 4096
	body := []byte(`{"model":"gpt-6-luna","input":"` + strings.Repeat("A", limit) + `"}`)
	for _, path := range []string{"/v1/responses", "/responses", "/backend-api/codex/responses", "/v1/chat/completions"} {
		for _, encoding := range []string{"gzip", "zstd"} {
			t.Run(path+"/"+encoding, func(t *testing.T) {
				wire := encodeGPTIngressBody(t, body, encoding)
				router := newGatewayRoutesTestRouterWithConfig(&config.Config{
					Gateway: config.GatewayConfig{MaxBodySize: limit, TextMaxBodySize: limit},
				})
				req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(wire))
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Content-Encoding", encoding)
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, req)
				if rec.Code != http.StatusRequestEntityTooLarge ||
					gjson.GetBytes(rec.Body.Bytes(), "error.message").String() != pkghttputil.BodyTooLargeMessage(limit) {
					t.Fatalf("expected explicit ingress 413, got status=%d body=%s", rec.Code, rec.Body.String())
				}
			})
		}
	}
}

func encodeGPTIngressBody(t *testing.T, body []byte, encoding string) []byte {
	t.Helper()
	switch encoding {
	case "gzip":
		var buf bytes.Buffer
		writer, err := gzip.NewWriterLevel(&buf, gzip.BestSpeed)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = writer.Write(body); err != nil {
			t.Fatal(err)
		}
		if err = writer.Close(); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	case "zstd":
		writer, err := zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedFastest), zstd.WithEncoderConcurrency(1))
		if err != nil {
			t.Fatal(err)
		}
		defer writer.Close()
		return writer.EncodeAll(body, nil)
	default:
		return body
	}
}
