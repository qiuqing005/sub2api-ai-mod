//go:build unit

package routes

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/handler/admin"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestGeminiOAuthPreauthRoutes(t *testing.T) {
	cfg := &config.Config{}
	cfg.Gemini.OAuth.ClientID, cfg.Gemini.OAuth.ClientSecret = "local-client", "local-secret"
	svc := service.NewGeminiOAuthService(nil, nil, nil, nil, cfg)
	defer svc.Stop()
	router := gin.New()
	registerGeminiOAuthRoutes(router.Group("/admin"), &handler.Handlers{Admin: &handler.AdminHandlers{
		Account: &admin.AccountHandler{}, GeminiOAuth: admin.NewGeminiOAuthHandler(svc),
	}})
	for _, tc := range []struct {
		method, endpoint, preauth string
		status                    int
	}{
		{http.MethodPost, "auth-url", "pa_missing", 503},
		{http.MethodPost, "exchange-code", "pa_missing", 503},
		{http.MethodPost, "auth-url", "", 200},
		{http.MethodPost, "exchange-code", "", 400},
		{http.MethodGet, "capabilities", "pa_missing", 200},
	} {
		r := httptest.NewRequest(tc.method, "/admin/gemini/oauth/"+tc.endpoint, strings.NewReader(`{"oauth_type":"ai_studio"}`))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Browser-Preauth", tc.preauth)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		require.Equal(t, tc.status, w.Code, tc.endpoint)
	}
}
