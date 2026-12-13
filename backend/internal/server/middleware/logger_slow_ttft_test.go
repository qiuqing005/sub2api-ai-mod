package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

func TestLogger_InitializesGatewayLatencyForExistingAndAliasRoutes(t *testing.T) {
	gin.SetMode(gin.TestMode)

	tests := []struct {
		name   string
		method string
		path   string
		want   bool
	}{
		{name: "v1 responses", method: http.MethodPost, path: "/v1/responses", want: true},
		{name: "bare responses", method: http.MethodPost, path: "/responses", want: true},
		{name: "codex responses", method: http.MethodPost, path: "/backend-api/codex/responses", want: true},
		{name: "v1 responses compact", method: http.MethodPost, path: "/v1/responses/compact", want: true},
		{name: "bare responses nested compact", method: http.MethodPost, path: "/responses/compact/detail", want: true},
		{name: "codex responses compact", method: http.MethodPost, path: "/backend-api/codex/responses/compact", want: true},
		{name: "codex responses nested compact", method: http.MethodPost, path: "/backend-api/codex/responses/compact/detail", want: true},
		{name: "v1 responses websocket", method: http.MethodGet, path: "/v1/responses", want: true},
		{name: "bare responses websocket", method: http.MethodGet, path: "/responses", want: true},
		{name: "codex responses websocket", method: http.MethodGet, path: "/backend-api/codex/responses", want: true},
		{name: "v1 chat completions", method: http.MethodPost, path: "/v1/chat/completions", want: true},
		{name: "bare chat completions", method: http.MethodPost, path: "/chat/completions", want: true},
		{name: "v1 messages", method: http.MethodPost, path: "/v1/messages", want: true},
		{name: "v1 image generations", method: http.MethodPost, path: "/v1/images/generations", want: true},
		{name: "bare image generations outside text TTFT aliases", method: http.MethodPost, path: "/images/generations", want: false},
		{name: "v1 image edits", method: http.MethodPost, path: "/v1/images/edits", want: true},
		{name: "bare image edits outside text TTFT aliases", method: http.MethodPost, path: "/images/edits", want: false},

		{name: "v1 models keeps existing coverage", method: http.MethodGet, path: "/v1/models", want: true},
		{name: "v1 usage keeps existing coverage", method: http.MethodGet, path: "/v1/usage", want: true},
		{name: "v1 embeddings keeps existing coverage", method: http.MethodPost, path: "/v1/embeddings", want: true},
		{name: "v1 message token count keeps existing coverage", method: http.MethodPost, path: "/v1/messages/count_tokens", want: true},
		{name: "bare message token count", method: http.MethodPost, path: "/messages/count_tokens", want: false},
		{name: "v1 response token count keeps existing coverage", method: http.MethodPost, path: "/v1/responses/input_tokens", want: true},
		{name: "bare response token count alias", method: http.MethodPost, path: "/responses/input_tokens", want: true},
		{name: "codex response token count", method: http.MethodPost, path: "/backend-api/codex/responses/input_tokens", want: true},
		{name: "image task read keeps existing coverage", method: http.MethodGet, path: "/v1/images/tasks/task-1", want: true},
		{name: "async image submission keeps existing coverage", method: http.MethodPost, path: "/v1/images/generations/async", want: true},
		{name: "v1 path coverage remains method independent", method: http.MethodGet, path: "/v1/chat/completions", want: true},
		{name: "openai responses compatibility prefix", method: http.MethodPost, path: "/openai/v1/responses", want: true},
		{name: "openai chat compatibility prefix", method: http.MethodPost, path: "/openai/v1/chat/completions", want: true},
		{name: "unrelated responses suffix", method: http.MethodPost, path: "/foo/responses", want: false},
		{name: "panel api", method: http.MethodPost, path: "/api/v1/admin/settings", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var ready bool
			var startedAt time.Time

			r := gin.New()
			r.Use(Logger())
			r.Any("/*path", func(c *gin.Context) {
				value, exists := c.Get(service.OpsLatencyObservationReadyKey)
				ready, _ = value.(bool)
				if !exists {
					ready = false
				}
				startedAt = c.GetTime(service.OpsLatencyObservationStartKey)
				c.Status(http.StatusNoContent)
			})

			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest(tt.method, tt.path, nil))
			if w.Code != http.StatusNoContent {
				t.Fatalf("status=%d", w.Code)
			}
			if ready != tt.want {
				t.Fatalf("latency observation ready=%v, want %v", ready, tt.want)
			}
			if got := !startedAt.IsZero(); got != tt.want {
				t.Fatalf("latency observation start present=%v, want %v", got, tt.want)
			}
		})
	}
}

func TestSlowGatewayLatencyFields_UsesGatewayRouteAliases(t *testing.T) {
	gin.SetMode(gin.TestMode)

	tests := []struct {
		name   string
		method string
		path   string
		want   bool
	}{
		{name: "bare responses", method: http.MethodPost, path: "/responses", want: true},
		{name: "codex responses compact", method: http.MethodPost, path: "/backend-api/codex/responses/compact", want: true},
		{name: "bare chat completions", method: http.MethodPost, path: "/chat/completions", want: true},
		{name: "v1 models keeps existing coverage", method: http.MethodGet, path: "/v1/models", want: true},
		{name: "response token count keeps existing coverage", method: http.MethodPost, path: "/v1/responses/input_tokens", want: true},
		{name: "alias coverage remains method independent", method: http.MethodGet, path: "/chat/completions", want: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(tt.method, tt.path, nil)

			fields, got := slowGatewayLatencyFields(c, slowGatewayTTFTLogThresholdMs)
			if got != tt.want {
				t.Fatalf("slow gateway request=%v, want %v; fields=%v", got, tt.want, fields)
			}
		})
	}
}

func TestLogger_AccessLogAddsSlowGatewayStageFields(t *testing.T) {
	gin.SetMode(gin.TestMode)
	sink := initMiddlewareTestLogger(t)

	r := gin.New()
	r.Use(Logger())
	r.POST("/v1/responses", func(c *gin.Context) {
		service.SetOpsLatencyMs(c, service.OpsAuthLatencyMsKey, 42)
		service.SetOpsLatencyMs(c, service.OpsRoutingLatencyMsKey, 318)
		service.SetOpsLatencyMs(c, service.OpsPreUpstreamLatencyMsKey, 521)
		service.SetOpsLatencyMs(c, service.OpsUpstreamLatencyMsKey, 2400)
		service.SetOpsLatencyMs(c, service.OpsHeadersToFirstVisibleMsKey, 20_986)
		service.SetOpsLatencyMs(c, service.OpsRequestToFirstVisibleMsKey, 21_500)
		service.SetOpsLatencyMs(c, service.OpsUserSlotWaitMsKey, 125)
		service.SetOpsLatencyMs(c, service.OpsAccountSlotWaitMsKey, 350)
		service.SetOpsLatencyMs(c, service.OpsResponseLatencyMsKey, 31_200)
		service.SetOpsLatencyMs(c, service.OpsTimeToFirstTokenMsKey, 23_907)
		c.Status(http.StatusOK)
	})

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/responses", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d", w.Code)
	}

	for _, event := range sink.list() {
		if event == nil || event.Message != "http request completed" {
			continue
		}
		if got := event.Fields["slow_ttft"]; got != true {
			t.Fatalf("slow_ttft=%v, want true", got)
		}
		if got := event.Fields["time_to_first_token_ms"]; got != int64(23_907) {
			t.Fatalf("time_to_first_token_ms=%v", got)
		}
		if got := event.Fields["upstream_header_latency_ms"]; got != int64(2_400) {
			t.Fatalf("upstream_header_latency_ms=%v", got)
		}
		if got := event.Fields["headers_to_first_visible_ms"]; got != int64(20_986) {
			t.Fatalf("headers_to_first_visible_ms=%v", got)
		}
		if got := event.Fields["pre_upstream_ms"]; got != int64(521) {
			t.Fatalf("pre_upstream_ms=%v", got)
		}
		if got := event.Fields["routing_latency_ms"]; got != int64(318) {
			t.Fatalf("routing_latency_ms=%v", got)
		}
		if got := event.Fields["request_to_first_visible_ms"]; got != int64(21_500) {
			t.Fatalf("request_to_first_visible_ms=%v", got)
		}
		if got := event.Fields["user_slot_wait_ms"]; got != int64(125) {
			t.Fatalf("user_slot_wait_ms=%v", got)
		}
		if got := event.Fields["account_slot_wait_ms"]; got != int64(350) {
			t.Fatalf("account_slot_wait_ms=%v", got)
		}
		return
	}
	t.Fatal("slow gateway access log event not found")
}

func TestLogger_AccessLogOmitsFastGatewayStageFields(t *testing.T) {
	gin.SetMode(gin.TestMode)
	sink := initMiddlewareTestLogger(t)

	r := gin.New()
	r.Use(Logger())
	r.GET("/v1/responses", func(c *gin.Context) {
		service.SetOpsLatencyMs(c, service.OpsTimeToFirstTokenMsKey, 9_999)
		c.Status(http.StatusOK)
	})

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/responses", nil))
	for _, event := range sink.list() {
		if event != nil && event.Message == "http request completed" {
			if _, exists := event.Fields["slow_ttft"]; exists {
				t.Fatalf("fast request unexpectedly has slow_ttft: %+v", event.Fields)
			}
			return
		}
	}
	t.Fatal("access log event not found")
}

func TestLogger_AccessLogMarksSlowFailedRequestWithoutTTFT(t *testing.T) {
	gin.SetMode(gin.TestMode)
	sink := initMiddlewareTestLogger(t)

	r := gin.New()
	r.Use(Logger())
	r.POST("/v1/responses", func(c *gin.Context) {
		service.SetOpsLatencyMs(c, service.OpsResponseLatencyMsKey, 18_000)
		service.SetOpsLatencyMs(c, service.OpsUpstreamTotalLatencyMsKey, 16_000)
		service.SetOpsLatencyMs(c, service.OpsUpstreamAttemptCountKey, 2)
		service.SetOpsLatencyMs(c, service.OpsUpstream429CountKey, 2)
		c.Status(http.StatusBadGateway)
	})

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/responses", nil))
	for _, event := range sink.list() {
		if event == nil || event.Message != "http request completed" {
			continue
		}
		if got := event.Fields["slow_gateway_request"]; got != true {
			t.Fatalf("slow_gateway_request=%v, want true", got)
		}
		if _, exists := event.Fields["slow_ttft"]; exists {
			t.Fatalf("failed request unexpectedly has slow_ttft: %+v", event.Fields)
		}
		if got := event.Fields["upstream_total_latency_ms"]; got != int64(16_000) {
			t.Fatalf("upstream_total_latency_ms=%v", got)
		}
		if got := event.Fields["upstream_429_count"]; got != int64(2) {
			t.Fatalf("upstream_429_count=%v", got)
		}
		return
	}
	t.Fatal("slow failed request access log event not found")
}
