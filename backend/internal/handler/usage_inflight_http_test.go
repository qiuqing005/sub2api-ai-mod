package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type inflightHttpFixture struct {
	service.UsageInflightStore
	err error
}

func (s inflightHttpFixture) ListUser(_ context.Context, _ int64) ([]service.UsageInflightSnapshot, error) {
	return []service.UsageInflightSnapshot{
		{UserID: 11, RequestID: "mine", Email: "internal", AccountName: "private", AccountID: 41, APIKeyName: "test", APIKeyID: 5, StartedAt: time.Now()},
		{UserID: 12, RequestID: "other", StartedAt: time.Now()},
	}, s.err
}

// Embedding a nil store ensures the count path never calls either list method.
type inflightCountFixture struct {
	service.UsageInflightStore
	owner  int64
	filter service.UsageInflightFilter
	err    error
}

func (s *inflightCountFixture) Count(_ context.Context, owner int64, filter service.UsageInflightFilter) (int, error) {
	s.owner, s.filter = owner, filter
	return 23, s.err
}

func TestUsageInflightCountOnlyHTTP(t *testing.T) {
	store := &inflightCountFixture{}
	service.SetUsageInflightStore(store)
	t.Cleanup(func() { service.SetUsageInflightStore(nil) })
	h := &UsageHandler{}
	r := gin.New()
	r.GET("/usage/inflight", func(c *gin.Context) {
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 11})
		h.Inflight(c)
	})
	query := "/usage/inflight?count_only=true&page_size=1&user_id=12&account_id=1&api_key_id=5&model=m"
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, query, nil))
	require.Equal(t, http.StatusOK, w.Code)
	require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	require.EqualValues(t, 11, store.owner)
	require.Equal(t, service.UsageInflightFilter{CountOnly: true, PageSize: 1, APIKeyID: 5, Model: "m"}, store.filter)
	require.Contains(t, w.Body.String(), `"items":[]`)
	require.Contains(t, w.Body.String(), `"total":23`)
	store.err = errors.New("incomplete")
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, query, nil))
	require.Equal(t, http.StatusServiceUnavailable, w.Code)
}

func TestUsageInflightUserHTTP(t *testing.T) {
	h := &UsageHandler{}
	t.Cleanup(func() { service.SetUsageInflightStore(nil) })
	for _, tc := range []struct {
		uid  int64
		err  error
		code int
	}{{0, nil, 401}, {11, nil, 200}, {11, errors.New("redis unavailable"), 503}} {
		service.SetUsageInflightStore(inflightHttpFixture{err: tc.err})
		r := gin.New()
		r.GET("/usage/inflight", func(c *gin.Context) {
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: tc.uid})
			h.Inflight(c)
		})
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/usage/inflight?user_id=12&account_id=1&api_key_id=5&page_size=250", nil))
		require.Equal(t, tc.code, w.Code)
		if w.Code != 200 {
			continue
		}
		require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
		var resp struct {
			Data struct {
				Items []map[string]any
				Total int
			}
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
		require.Equal(t, 1, resp.Data.Total)
		require.Len(t, resp.Data.Items, 1)
		row := resp.Data.Items[0]
		require.Equal(t, "mine", row["request_id"])
		require.Equal(t, "test", row["api_key_name"])
		require.Contains(t, w.Body.String(), `"page_size":100`)
		for _, key := range []string{"user_id", "account_id", "email", "account_name", "ip_address", "upstream_endpoint"} {
			require.NotContains(t, row, key)
		}
		require.Nil(t, row["output_tokens"])
		require.Nil(t, row["first_token_ms"])
	}
}
