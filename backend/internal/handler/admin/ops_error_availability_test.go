//go:build unit

package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type availabilityOpsRepo struct {
	service.OpsRepository
	detail *service.OpsErrorLogDetail
}

func (r *availabilityOpsRepo) GetErrorLogByID(context.Context, int64) (*service.OpsErrorLogDetail, error) {
	return r.detail, nil
}

func TestOpsAvailabilityAdminDetail(t *testing.T) {
	entry := &service.OpsInsertErrorLogInput{CreatedAt: time.Now(), ErrorPhase: "routing", StatusCode: 503}
	service.OpsRequestAvailability{Selection: &service.OpsSelectionSummary{Pool: 0}}.Attach(entry)
	require.NotNil(t, entry.UpstreamErrorDetail)
	repo := &availabilityOpsRepo{detail: &service.OpsErrorLogDetail{
		OpsErrorLog:         service.OpsErrorLog{ID: 9, StatusCode: 503, Phase: "routing"},
		UpstreamErrorDetail: *entry.UpstreamErrorDetail, ErrorBody: "original",
	}}
	h := NewOpsHandler(service.NewOpsService(repo, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil))
	router := gin.New()
	router.GET("/request-errors/:id", h.GetRequestError)
	read := func() map[string]any {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/request-errors/9", nil))
		require.Equal(t, 200, w.Code)
		var response struct{ Data map[string]any }
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &response))
		return response.Data
	}
	data := read()
	require.Equal(t, "original", data["error_body"])
	require.NotContains(t, data, "upstream_error_detail")
	require.Equal(t, map[string]any{"selection": map[string]any{"pool": float64(0)}}, data["account_availability"])
	require.Equal(t, *entry.UpstreamErrorDetail, repo.detail.UpstreamErrorDetail)
	repo.detail.Phase = "upstream"
	require.NotContains(t, read(), "account_availability")
	repo.detail.Phase = "routing"
	repo.detail.UpstreamErrorDetail = "legacy"
	legacy := read()
	require.Equal(t, "legacy", legacy["upstream_error_detail"])
	require.NotContains(t, legacy, "account_availability")
}
