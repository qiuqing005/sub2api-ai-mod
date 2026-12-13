//go:build unit

package handler

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestOpenAIResponseProtectionExhaustionReturnsRetryableServerError(t *testing.T) {
	gin.SetMode(gin.TestMode)
	message := "Upstream response protection is temporarily unavailable, please retry"
	failoverErr := &service.UpstreamFailoverError{
		StatusCode:             http.StatusServiceUnavailable,
		ResponseBody:           []byte(`{"type":"error","error":{"code":"upstream_error","type":"internal_error","message":"response protection is unavailable"}}`),
		RetryableOnSameAccount: true,
		RequestScopedTransient: true,
		SameAccountRetryMax:    1,
		Reason:                 service.OpenAIResponseProtectionUnavailableReason,
		ClientStatusCode:       http.StatusServiceUnavailable,
		ClientMessage:          message,
	}
	require.True(t, failoverErr.IsOpenAIRetryableServerError())

	t.Run("native_openai", func(t *testing.T) {
		recorder := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(recorder)
		(&OpenAIGatewayHandler{}).handleFailoverExhausted(c, failoverErr, false)
		require.Equal(t, http.StatusServiceUnavailable, recorder.Code)
		require.Equal(t, "server_error", gjson.Get(recorder.Body.String(), "error.type").String())
		require.Equal(t, message, gjson.Get(recorder.Body.String(), "error.message").String())
	})

	t.Run("responses_compat", func(t *testing.T) {
		recorder := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(recorder)
		(&GatewayHandler{}).handleResponsesFailoverExhausted(c, failoverErr, false)
		require.Equal(t, http.StatusServiceUnavailable, recorder.Code)
		require.Equal(t, "server_error", gjson.Get(recorder.Body.String(), "error.code").String())
	})

	t.Run("anthropic_compat", func(t *testing.T) {
		recorder := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(recorder)
		(&OpenAIGatewayHandler{}).handleAnthropicFailoverExhausted(c, failoverErr, false)
		require.Equal(t, http.StatusServiceUnavailable, recorder.Code)
	})

	t.Run("same_account_retry_is_bounded", func(t *testing.T) {
		account := &service.Account{ID: 12, Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth}
		limit := effectiveSameAccountRetryLimit(failoverErr, account)
		require.Equal(t, 1, limit)
		require.True(t, sameAccountRetryAllowed(failoverErr, 0, limit))
		require.False(t, sameAccountRetryAllowed(failoverErr, 1, limit))
	})
}
