//go:build unit

package admin

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestBrowserPreauthWrapperLeavesLegacyRequestsUntouched(t *testing.T) {
	gin.SetMode(gin.TestMode)
	body := strings.Repeat("x", 3<<20)
	router := gin.New()
	h := &AccountHandler{}
	router.POST("/auth", h.WithBrowserPreauth("openai", func(c *gin.Context) {
		got, err := io.ReadAll(c.Request.Body)
		require.NoError(t, err)
		require.Equal(t, body, string(got))
		c.Status(http.StatusNoContent)
	}))
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/auth", strings.NewReader(body)))
	require.Equal(t, http.StatusNoContent, w.Code)
}
