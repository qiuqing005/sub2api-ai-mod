//go:build unit

package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestForwardAsResponses_ThinkingDisplaySurvivesFinalWireNormalization(t *testing.T) {
	for _, accountType := range []string{AccountTypeOAuth, AccountTypeAPIKey} {
		t.Run(accountType, func(t *testing.T) {
			account := &Account{ID: 501, Platform: PlatformAnthropic, Type: accountType, Concurrency: 1,
				Credentials: map[string]any{"access_token": "fixture-token", "api_key": "fixture-key"}}
			body := []byte(`{"model":"claude-opus-5-5","stream":true,"reasoning":{"effort":"xhigh"},"input":"hello"}`)
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(string(body)))
			BeginOpsGatewayLatencyObservation(c)
			trace := &OpsSlowRequestTrace{Started: time.Now()}
			c.Set(OpsSlowRequestTraceKey, trace)
			upstream := &outputBudgetAnthropicUpstream{}
			svc := &GatewayService{cfg: &config.Config{}, httpUpstream: upstream}
			result, err := svc.ForwardAsResponses(context.Background(), c, account, body, nil)
			require.NoError(t, err)
			require.Equal(t, "summarized", gjson.GetBytes(upstream.lastBody, "thinking.display").String())
			require.Equal(t, "xhigh", gjson.GetBytes(upstream.lastBody, "output_config.effort").String())
			require.Equal(t, "xhigh", *result.ReasoningEffort)
			require.NotNil(t, result.FirstTokenMs)
			require.EqualValues(t, 1, opsContextInt64(c, OpsUpstreamAttemptCountKey))
			require.True(t, opsContextValuePresent(c, OpsRequestToFirstVisibleMsKey))
			require.True(t, opsContextValuePresent(c, OpsHeadersToFirstVisibleMsKey))
			require.NotNil(t, trace.FirstEventMs)
			require.NotNil(t, trace.FirstTextMs)
			require.Equal(t, "summarized", trace.Upstream["thinking_display"])
		})
	}
}
