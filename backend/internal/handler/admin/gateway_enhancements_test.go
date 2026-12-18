//go:build unit

package admin

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestGatewayEnhancementsAdminRoundTrip(t *testing.T) {
	repo := &settingHandlerRepoStub{values: map[string]string{}}
	svc := service.NewSettingService(repo, &config.Config{Default: config.DefaultConfig{UserConcurrency: 5}})
	h := NewSettingHandler(svc, nil, nil, nil, nil, nil, nil)
	send := func(handler gin.HandlerFunc, body string, status int) string {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest("PUT", "/", strings.NewReader(body))
		c.Request.Header.Set("Content-Type", "application/json")
		handler(c)
		require.Equal(t, status, rec.Code, rec.Body.String())
		return rec.Body.String()
	}
	configJSON := `{"claude_cache_prefix":true,"rebind_policy":"hard","subagent_affinity":"parent","model_rebind":{"m*":"fixed"},"rules_enabled":true,"rules":[{"id":"r","name":"demo","enabled":true,"model":"*","action":"delete","path":"external_web_access"}]}`
	for _, body := range []string{`{"gateway_enhancements":` + configJSON + `}`, `{"promo_code_enabled":true}`} {
		out := send(h.UpdateSettings, body, 200)
		var resp struct {
			Data struct {
				Policy service.GatewayEnhancements `json:"gateway_enhancements"`
			} `json:"data"`
		}
		require.NoError(t, json.Unmarshal([]byte(out), &resp))
		require.True(t, resp.Data.Policy.ClaudeCachePrefix)
		require.Equal(t, "fixed", resp.Data.Policy.ModelRebind["m*"])
	}
	require.NotContains(t, repo.lastUpdates, "gateway_enhancements")
	send(h.UpdateSettings, `{"gateway_enhancements":null}`, 400)
	send(h.UpdateSettings, `{"gateway_enhancements":`+strings.Replace(configJSON, `"rules_enabled":true,`, "", 1)+`}`, 400)
	send(h.UpdateSettings, `{"gateway_enhancements":`+strings.Replace(configJSON, `"claude_cache_prefix":true`, `"claude_cache_prefix":null`, 1)+`}`, 400)
	send(h.UpdateSettings, `{"gateway_enhancements":`+strings.Replace(configJSON, "external_web_access", "model", 1)+`}`, 400)
	out := send(h.PreviewGatewayRules, `{"config":`+configJSON+`,"input":{"body":{"external_web_access":true,"model":"m"}}}`, 200)
	require.Contains(t, out, `"hits":["r"]`)
	require.NotContains(t, out, `external_web_access`)
	require.Zero(t, svc.GatewayRuleHits()["r"])
	send(h.DetachStickyBindings, `{"account_id":1}`, 400)
	send(h.DetachStickyBindings, `{"scope":"session","account_id":1}`, 400)
	send(h.DetachStickyBindings, `{"scope":"account","account_id":0}`, 400)
}
