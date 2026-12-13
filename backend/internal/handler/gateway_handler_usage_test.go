package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/usagestats"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

type cachedReportFixture struct {
	dailyUsageRepoStub
	summaries, models int
}

func (f *cachedReportFixture) GetAPIKeyDashboardStats(context.Context, int64) (*usagestats.UserDashboardStats, error) {
	f.summaries++
	return &usagestats.UserDashboardStats{TotalRequests: 13}, nil
}

func (f *cachedReportFixture) GetModelStatsWithFilters(_ context.Context, _, _ time.Time, user, key, _, _ int64, _ *int16, _ *bool, _ *int8) ([]usagestats.ModelStat, error) {
	f.models++
	return []usagestats.ModelStat{{Model: "fixture", Requests: user + key}}, nil
}

type reportWalletFixture struct {
	service.UserRepository
	balance float64
	reads   int
}

func (f *reportWalletFixture) GetByID(_ context.Context, id int64) (*service.User, error) {
	f.reads++
	return &service.User{ID: id, Balance: f.balance}, nil
}
func (*reportWalletFixture) GetUserAvatar(context.Context, int64) (*service.UserAvatar, error) {
	return nil, nil
}

func TestUsageReportsCachedButWalletLive(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer rdb.Close()
	repo := &cachedReportFixture{}
	wallet := &reportWalletFixture{balance: 10}
	cfg := &config.Config{Dashboard: config.DashboardCacheConfig{Enabled: true, StatsFreshTTLSeconds: 15}}
	h := GatewayHandler{usageService: service.ProvideUsageService(repo, nil, nil, nil, rdb, cfg), userService: service.NewUserService(wallet, nil, nil, nil)}
	fetch := func(path string) map[string]any {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodGet, path, nil)
		c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{ID: 2, UserID: 1, Status: service.StatusAPIKeyActive})
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 1})
		h.Usage(c)
		require.Equal(t, http.StatusOK, w.Code)
		var b map[string]any
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &b))
		return b
	}
	const report = "/v1/usage?start_date=2026-10-01&end_date=2026-10-31"
	first := fetch(report)
	require.Equal(t, 10.0, first["balance"])
	require.True(t, repo.called)
	require.Len(t, mr.Keys(), 3)
	repo.called = false
	wallet.balance = 7.25
	second := fetch(report)
	require.Equal(t, 7.25, second["remaining"])
	require.Equal(t, 2, wallet.reads)
	require.False(t, repo.called)
	require.Equal(t, 1, repo.summaries)
	require.Equal(t, 1, repo.models)
	require.Equal(t, first["model_stats"], second["model_stats"])
	require.Equal(t, first["usage"], second["usage"])
	fetch("/v1/usage?start_date=2026-10-02&end_date=2026-10-31")
	require.Equal(t, 2, repo.models)
}

func TestUsageUnrestrictedIncludesWeeklyWindowStart(t *testing.T) {
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodGet, "/v1/usage", nil)

	weeklyWindowStart := time.Date(2026, time.July, 13, 0, 30, 0, 0, time.FixedZone("UTC+8", 8*60*60))
	c.Set(string(middleware.ContextKeySubscription), &service.UserSubscription{
		WeeklyWindowStart: &weeklyWindowStart,
	})

	handler := &GatewayHandler{}
	handler.usageUnrestricted(
		c,
		context.Background(),
		&service.APIKey{Group: &service.Group{
			Name:             "Weekly plan",
			SubscriptionType: service.SubscriptionTypeSubscription,
		}},
		middleware.AuthSubject{},
		nil,
		nil,
		nil,
	)

	require.Equal(t, http.StatusOK, recorder.Code)
	var response struct {
		Subscription struct {
			WeeklyWindowStart *time.Time `json:"weekly_window_start"`
		} `json:"subscription"`
	}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &response))
	require.NotNil(t, response.Subscription.WeeklyWindowStart)
	require.True(t, weeklyWindowStart.Equal(*response.Subscription.WeeklyWindowStart))
}
