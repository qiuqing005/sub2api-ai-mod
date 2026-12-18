//go:build unit

package routes

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	adminhandler "github.com/Wei-Shaw/sub2api/internal/handler/admin"
	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
	"github.com/Wei-Shaw/sub2api/internal/pkg/sealedtemp"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestUsageResourcesAdminRoute(t *testing.T) {
	const path = "/api/v1/admin/ops/usage-resources"
	const overview = "/api/v1/admin/ops/dashboard/overview"
	cfg := &config.Config{Ops: config.OpsConfig{Enabled: true}}
	ops := service.NewOpsService(nil, nil, cfg, nil, nil, nil, nil, nil, nil, nil, nil)
	h := &handler.Handlers{Admin: &handler.AdminHandlers{Ops: adminhandler.NewOpsHandler(ops)}}
	settings := service.NewSettingService(nil, nil)
	settings.SetScopedAdminKeyRepository(&scopedRouteKeys{})
	auth := middleware.NewAdminAuthMiddleware(nil, service.NewUserService(&scopedRouteUsers{}, nil, nil, nil), settings, nil)
	router := gin.New()
	RegisterAdminRoutes(router.Group("/api/v1"), h, auth,
		middleware.AuditLogMiddleware(func(c *gin.Context) { c.Next() }),
		middleware.StepUpAuthMiddleware(func(c *gin.Context) { c.Next() }), nil, nil)
	keyFor := func(policy adminaccess.Policy) string {
		t.Helper()
		key, _, err := settings.CreateScopedAdminKey(context.Background(), service.ScopedAdminKeyInput{
			Name: "resources", Enabled: true, Policy: policy, ConfirmFullAccess: policy.FullAccess,
		}, 9)
		require.NoError(t, err)
		return key
	}
	get := func(url, key string, want int) string {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, url, nil)
		req.Header.Set("x-api-key", key)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		require.Equal(t, want, rec.Code, rec.Body.String())
		return rec.Body.String()
	}

	get(path, "", http.StatusUnauthorized)
	limited := keyFor(adminaccess.Policy{GlobalPermissions: []string{"usage.read"}})
	get(path, limited, http.StatusForbidden)
	get(overview, limited, http.StatusForbidden)
	admin := keyFor(adminaccess.Policy{FullAccess: true})
	body := get(path, admin, http.StatusOK)
	var resp struct {
		Code    int            `json:"code"`
		Message string         `json:"message"`
		Data    map[string]any `json:"data"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &resp))
	require.Zero(t, resp.Code)
	require.Equal(t, "success", resp.Message)
	require.IsType(t, "", resp.Data["created_at"])
	_, err := time.Parse(time.RFC3339, resp.Data["created_at"].(string))
	require.NoError(t, err)
	used, limit := sealedtemp.UsageBytes()
	require.EqualValues(t, used, resp.Data["cache_disk_used_bytes"])
	require.EqualValues(t, limit, resp.Data["cache_disk_limit_bytes"])
	require.NotContains(t, resp.Data, "cpu_source")
	require.NotContains(t, resp.Data, "cpu_usage_percent")
	reader := keyFor(adminaccess.Policy{GlobalPermissions: []string{"ops.read"}})
	require.JSONEq(t, body, get(path, reader, http.StatusOK))

	// A cached snapshot must never outlive the monitoring guard.
	cfg.Ops.Enabled = false
	disabled := get(path, reader, http.StatusNotFound)
	require.Contains(t, disabled, `"reason":"OPS_DISABLED"`)
	require.JSONEq(t, get(overview, reader, http.StatusNotFound), disabled)
}
