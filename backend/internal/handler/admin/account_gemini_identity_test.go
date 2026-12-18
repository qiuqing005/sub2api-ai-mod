//go:build unit

package admin

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestApplyOAuthCredentialsGeminiDoesNotCarryPreviousSubject(t *testing.T) {
	stub := newStubAdminService()
	stub.getAccountResult = &service.Account{ID: 1, Platform: service.PlatformGemini, Type: service.AccountTypeOAuth,
		Credentials: map[string]any{"sub": "previous", "email": "previous@example.invalid", "access_token": "before", "model_mapping": "keep"}}
	handler := NewAccountHandler(stub, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	router := gin.New()
	router.POST("/accounts/:id/apply-oauth-credentials", handler.ApplyOAuthCredentials)
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/accounts/1/apply-oauth-credentials", strings.NewReader(
		`{"type":"oauth","credentials":{"access_token":"after","refresh_token":"new","email":"next@example.invalid"}}`))
	request.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(recorder, request)
	require.Equal(t, http.StatusOK, recorder.Code)
	creds := stub.lastUpdateAccountInput.Credentials
	require.NotContains(t, creds, "sub")
	require.Equal(t, "next@example.invalid", creds["email"])
	require.Equal(t, "keep", creds["model_mapping"])
}
