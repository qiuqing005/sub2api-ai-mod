package handler

import (
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// The same HTTP error is labelled differently solely by the attribution marker.
func TestDiagnoseOpsResponses413AttributionDependsOnUpstreamContext(t *testing.T) {
	for _, marked := range []bool{false, true} {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		if marked {
			c.Set(service.OpsUpstreamStatusCodeKey, 413)
		}
		body := []byte(`{"error":{"code":"server_error","message":"Request exceeds the maximum size"}}`)
		parsed := parseOpsErrorResponse(body)
		errType := normalizeOpsErrorType(parsed.ErrorType, parsed.Code)
		phase, _, owner, source := classifyOpsErrorLog(c, errType, parsed.Message, parsed.Code, 413)
		require.Equal(t, "api_error", errType)
		if marked {
			require.Equal(t, "upstream", phase)
			require.Equal(t, "provider", owner)
			require.Equal(t, "upstream_http", source)
		} else {
			require.Equal(t, "internal", phase)
			require.Equal(t, "platform", owner)
			require.Equal(t, "gateway", source)
		}
	}
}
