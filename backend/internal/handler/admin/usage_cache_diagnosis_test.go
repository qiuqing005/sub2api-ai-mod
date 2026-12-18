//go:build unit

package admin

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type cacheDiagnosisTestRepo struct {
	service.UsageLogRepository
	err    error
	called bool
}

func (r *cacheDiagnosisTestRepo) CacheDiagnosisRows(ctx context.Context, id int64) (*service.CacheDiagnosisRows, error) {
	r.called = true
	if r.err != nil {
		return nil, r.err
	}
	return &service.CacheDiagnosisRows{Current: service.CacheDiagnosisRow{SessionID: "secret", AccountID: 42, Input: 1}}, nil
}

func TestCacheDiagnosisHandler(t *testing.T) {
	gin.SetMode(gin.TestMode)
	repo := &cacheDiagnosisTestRepo{}
	h := NewUsageHandler(service.NewUsageService(repo, nil, nil, nil), nil, nil, nil)
	router := gin.New()
	router.GET("/admin/usage/:id/cache-diagnosis", h.CacheDiagnosis)
	request := func(path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		require.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
		return rec
	}
	if !service.UsageInspectionEnabled() {
		rec := request("/admin/usage/1/cache-diagnosis")
		require.Equal(t, http.StatusNotFound, rec.Code)
		require.False(t, repo.called)
		return
	}
	rec := request("/admin/usage/no/cache-diagnosis")
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.False(t, repo.called)
	rec = request("/admin/usage/1/cache-diagnosis")
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), `"status":"no_history"`)
	require.NotContains(t, rec.Body.String(), "secret")
	require.NotContains(t, rec.Body.String(), "account_id")
	repo.err = sql.ErrNoRows
	rec = request("/admin/usage/1/cache-diagnosis")
	require.Equal(t, http.StatusNotFound, rec.Code)
}
