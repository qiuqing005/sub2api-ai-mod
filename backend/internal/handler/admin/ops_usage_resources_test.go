package admin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestUsageResourcesMonitoringGuard(t *testing.T) {
	get := func(h *OpsHandler, want int) string {
		t.Helper()
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/admin/ops/usage-resources", nil)
		h.GetUsageResources(c)
		require.Equal(t, want, rec.Code)
		return rec.Body.String()
	}
	get(NewOpsHandler(nil), http.StatusServiceUnavailable)
	settings := newTestSettingRepo()
	svc := service.NewOpsService(nil, settings, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	h := NewOpsHandler(svc)
	get(h, http.StatusOK)
	settings.values[service.SettingKeyOpsMonitoringEnabled] = "false"
	require.NoError(t, svc.RefreshRuntimeSettings(context.Background()))
	disabled := get(h, http.StatusNotFound)
	require.Contains(t, disabled, `"reason":"OPS_DISABLED"`)
	require.NotContains(t, disabled, `"data"`)
}
