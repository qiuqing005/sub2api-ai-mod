package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type drainSettingsRepo struct {
	settingHandlerRepoStub
	fail bool
}

func (r *drainSettingsRepo) SetMultiple(ctx context.Context, settings map[string]string) error {
	if r.fail {
		return errors.New("test write failed")
	}
	return r.settingHandlerRepoStub.SetMultiple(ctx, settings)
}

func TestNonStreamDrainAdminAPI(t *testing.T) {
	const key = "non_stream_drain_settings"
	repo := &drainSettingsRepo{}
	cfg := &config.Config{Default: config.DefaultConfig{UserConcurrency: 5}}
	cfg.Gateway.NonStreamClientDisconnectTimeout = 480
	svc := service.NewSettingService(repo, cfg)
	h := NewSettingHandler(svc, nil, nil, nil, nil, nil, nil)
	api := gin.New()
	api.GET("/settings", h.GetSettings)
	api.PUT("/settings", h.UpdateSettings)
	api.GET("/usage/drain-stats", h.GetDrainStats)
	send := func(path, data string, status int) map[string]any {
		t.Helper()
		method := http.MethodGet
		if data != "" {
			method = http.MethodPut
		}
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(method, path, bytes.NewBufferString(data))
		req.Header.Set("Content-Type", "application/json")
		api.ServeHTTP(rec, req)
		require.Equal(t, status, rec.Code, rec.Body.String())
		if path == "/usage/drain-stats" {
			require.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
		}
		if status != http.StatusOK {
			return nil
		}
		var out response.Response
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out))
		return out.Data.(map[string]any)
	}
	initial := send("/settings", "", 200)[key].(map[string]any)
	require.EqualValues(t, 480, initial["timeout_seconds"])
	require.Zero(t, initial["max_concurrent"])
	require.NotContains(t, repo.values, key)
	for _, bad := range []string{
		`null`, `{}`, `{"timeout_seconds":30}`, `{"max_concurrent":1}`,
		`{"timeout_seconds":null,"max_concurrent":0}`, `{"timeout_seconds":-1,"max_concurrent":0}`,
		`{"timeout_seconds":29,"max_concurrent":0}`, `{"timeout_seconds":3601,"max_concurrent":0}`,
		`{"timeout_seconds":30,"max_concurrent":-1}`, `{"timeout_seconds":30,"max_concurrent":100001}`,
		`{"timeout_seconds":30,"max_concurrent":1.5}`,
	} {
		send("/settings", `{"non_stream_drain_settings":`+bad+`}`, 400)
	}
	require.Equal(t, 480, svc.CurrentNonStreamDrainSettings(0).TimeoutSeconds)
	got := send("/settings", `{"non_stream_drain_settings":{"timeout_seconds":30,"max_concurrent":2}}`, 200)[key]
	require.Equal(t, got, send("/settings", `{"promo_code_enabled":true}`, 200)[key])
	require.NotContains(t, repo.lastUpdates, key)
	require.Equal(t, got, send("/settings", "", 200)[key])
	stats := send("/usage/drain-stats", "", 200)
	require.EqualValues(t, 30, stats["timeout_seconds"])
	require.EqualValues(t, 2, stats["max_concurrent"])
	for _, name := range []string{"active", "completed", "timed_out", "unbilled", "rejected"} {
		require.Contains(t, stats, name)
	}
	require.Len(t, stats, 7)
	repo.fail = true
	send("/settings", `{"non_stream_drain_settings":{"timeout_seconds":3600,"max_concurrent":100000}}`, 500)
	require.Equal(t, service.NonStreamDrainSettings{TimeoutSeconds: 30, MaxConcurrent: 2}, svc.CurrentNonStreamDrainSettings(0))
	repo.fail = false
	send("/settings", `{"non_stream_drain_settings":{"timeout_seconds":0,"max_concurrent":0}}`, 200)
	require.Zero(t, svc.CurrentNonStreamDrainSettings(480))
	send("/settings", `{"extension_flags":{"usage_inflight_enabled":false,"usage_inspection_enabled":false}}`, 200)
	defer send("/settings", `{"extension_flags":{"usage_inflight_enabled":true,"usage_inspection_enabled":true}}`, 200)
	send("/usage/drain-stats", "", 404)
	api.GET("/usage/:id/cache-diagnosis", (&UsageHandler{}).CacheDiagnosis)
	send("/usage/1/cache-diagnosis", "", 404)
}
