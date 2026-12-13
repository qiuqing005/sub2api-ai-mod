package routes

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/handler"
	adminhandler "github.com/Wei-Shaw/sub2api/internal/handler/admin"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestOpsSlowDiagnosticIsAdminOnly(t *testing.T) {
	router := gin.New()
	h := &handler.Handlers{Admin: &handler.AdminHandlers{Ops: adminhandler.NewOpsHandler(nil)}}
	auth := middleware.AdminAuthMiddleware(func(c *gin.Context) {
		status := http.StatusUnauthorized
		if c.GetHeader("Authorization") != "" {
			status = http.StatusForbidden
		}
		c.AbortWithStatus(status)
	})
	RegisterAdminRoutes(router.Group("/api/v1"), h, auth,
		middleware.AuditLogMiddleware(func(c *gin.Context) { c.Next() }),
		middleware.StepUpAuthMiddleware(func(c *gin.Context) { c.Next() }), nil, nil)
	for _, token := range []string{"", "Bearer ordinary-user"} {
		req := httptest.NewRequest("GET", "/api/v1/admin/ops/requests/diagnostic?request_id=test", nil)
		req.Header.Set("Authorization", token)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if token == "" {
			require.Equal(t, 401, rec.Code)
		} else {
			require.Equal(t, 403, rec.Code)
		}
	}
}
