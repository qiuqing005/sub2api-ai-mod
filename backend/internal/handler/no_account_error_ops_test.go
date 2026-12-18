//go:build unit

package handler

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestOpsAvailabilityFinalClassification(t *testing.T) {
	for _, tc := range []struct {
		status  int
		filters string
	}{
		{503, "quota_auto_pause_7d=1 runtime_blocked=1"},
		{429, "model_rate_limited=2"},
		{404, "model_rate_limited=2"},
	} {
		t.Run(http.StatusText(tc.status), func(t *testing.T) {
			setupOpsErrorLogTestQueue(t, 1)
			repo := &ingressRejectOpsRepo{}
			ops := service.NewOpsService(repo, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
			router := gin.New()
			router.Use(OpsErrorLoggerMiddleware(ops))
			now := time.Now().UTC()
			snapshot := service.ModelAvailabilitySnapshot{
				ObservedAt: now, Configured: 3, ModelSupported: 2, RateLimited: 2, EarliestRecoveryAt: now.Add(time.Hour),
			}
			router.POST("/v1/responses", func(c *gin.Context) {
				diag := &fakeDiagnoser{resp: service.ModelAvailabilityDiagnosis{
					HasAccountsInPool: true, HasModelSupport: tc.status != 404, RetryAfterSeconds: 60, Snapshot: snapshot,
				}}
				err := fmt.Errorf("%w supporting model: internal-name (pool=2, filtered: %s)", service.ErrNoAvailableAccounts, tc.filters)
				cls := classifyNoAccountErrorFromGin(c, diag, &service.APIKey{GroupID: ptrInt64(5)}, "internal-name", "public", "openai")
				cls = classifySelectionFailureError(err, cls)
				if !cls.ModelNotFound {
					markOpsRoutingCapacityLimitedIfNoAvailable(c, err)
				}
				c.JSON(cls.Status, gin.H{"error": gin.H{"type": cls.ErrType, "message": cls.Message}})
			})
			w := httptest.NewRecorder()
			router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/responses", nil))
			require.Equal(t, tc.status, w.Code)
			if tc.status == 404 {
				require.Empty(t, w.Header().Get("Retry-After"))
			} else {
				require.Equal(t, "60", w.Header().Get("Retry-After"))
			}
			require.NotContains(t, w.Body.String(), "internal-name")
			require.EqualValues(t, 1, OpsErrorLogQueueLength())
			flushOpsErrorLogBatch([]opsErrorLogJob{<-opsErrorLogQueue})
			require.Len(t, repo.entries, 1)
			entry := repo.entries[0]
			require.JSONEq(t, w.Body.String(), entry.ErrorBody)
			if tc.status != 503 {
				require.Nil(t, entry.UpstreamErrorDetail)
				return
			}
			require.JSONEq(t, `{"error":{"type":"api_error","message":"Service temporarily unavailable"}}`, w.Body.String())
			require.Equal(t, "routing", entry.ErrorPhase)
			require.Nil(t, entry.UpstreamErrorsJSON)
			require.NotNil(t, entry.UpstreamErrorDetail)
			require.NotContains(t, *entry.UpstreamErrorDetail, "internal-name")
			detail := &service.OpsErrorLogDetail{
				OpsErrorLog: service.OpsErrorLog{Phase: entry.ErrorPhase, StatusCode: entry.StatusCode, Message: entry.ErrorMessage},
				ErrorBody:   entry.ErrorBody, UpstreamErrorDetail: *entry.UpstreamErrorDetail,
			}
			saved := service.OpsRequestAvailabilityFromDetail(detail)
			require.NotNil(t, saved)
			require.Equal(t, snapshot, saved.Snapshot)
			require.NotNil(t, saved.Selection)
			require.Len(t, saved.Selection.Filtered, 2)
			user, err := json.Marshal(service.ToUserErrorRequestDetail(detail))
			require.NoError(t, err)
			require.NotContains(t, string(user), "availability")
			require.NotContains(t, string(user), "runtime_blocked")
			require.NotContains(t, string(user), "earliest_recovery_at")
		})
	}
}
