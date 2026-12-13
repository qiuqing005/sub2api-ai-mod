package routes

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	adminhandler "github.com/Wei-Shaw/sub2api/internal/handler/admin"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

type trafficAccessRepo struct {
	service.UsageLogRepository
	service.TrafficRepository
}

func (*trafficAccessRepo) Traffic(_ context.Context, f service.TrafficFilter) (*service.TrafficReport, error) {
	return &service.TrafficReport{Items: []service.TrafficEvent{{UserID: f.UserID}}}, nil
}

func (*trafficAccessRepo) TrafficKeyOptions(_ context.Context, owner int64, _ string) ([]service.TrafficKeyOption, error) {
	return []service.TrafficKeyOption{{ID: owner}}, nil
}

func TestTrafficHTTPRoleBoundaries(t *testing.T) {
	now := time.Now()
	users := &mcpOAuthRouteUsers{user: &service.User{ID: 7, Role: service.RoleUser, Status: service.StatusActive, LastActiveAt: &now}}
	userSvc := service.NewUserService(users, nil, nil, nil)
	cfg := &config.Config{}
	cfg.JWT.Secret, cfg.JWT.ExpireHour = uuid.NewString(), 1
	auth := service.NewAuthService(nil, users, nil, nil, cfg, nil, nil, nil, nil, nil, nil, nil, nil)
	token, err := auth.GenerateToken(context.Background(), users.user)
	require.NoError(t, err)
	usage := service.NewUsageService(&trafficAccessRepo{}, users, nil, nil)
	h := &handler.Handlers{Usage: handler.NewUsageHandler(usage, nil, nil, nil, nil), Admin: &handler.AdminHandlers{Usage: adminhandler.NewUsageHandler(usage, nil, nil, nil)}}
	r := gin.New()
	v1 := r.Group("/api/v1")
	next := func(c *gin.Context) { c.Next() }
	RegisterUserRoutes(v1, h, middleware.NewJWTAuthMiddleware(auth, userSvc, nil, nil), next, nil, nil)
	RegisterAdminRoutes(v1, h, middleware.NewAdminAuthMiddleware(auth, userSvc, nil, nil), next, next, nil, nil)
	for _, tc := range []struct {
		path   string
		signed bool
		status int
		want   string
	}{
		{"/usage/traffic", false, 401, ""},
		{"/usage/traffic?user_id=999", true, 200, `"user_id":7`},
		{"/usage/traffic/keys?user_id=999", true, 200, `"id":7`},
		{"/admin/usage/traffic/health", false, 401, ""},
		{"/admin/usage/traffic/health", true, 403, ""},
		{"/admin/usage/traffic/connection?request_id=unknown", true, 403, ""},
		{"/admin/usage/traffic?user_id=999", true, 403, ""},
	} {
		req := httptest.NewRequest(http.MethodGet, "/api/v1"+tc.path, nil)
		if tc.signed {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		require.Equal(t, tc.status, w.Code, "%s: %s", tc.path, w.Body.String())
		if tc.want != "" {
			require.Contains(t, w.Body.String(), tc.want)
		}
	}
}
