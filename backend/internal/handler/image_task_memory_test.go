//go:build unit

package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestAsyncImageMemoryTakesOverUploadCapacity(t *testing.T) {
	budget := httputil.NewBodyMemoryBudget(24 << 20)
	ctx, release := httputil.WithRequestBodyMemoryBudget(context.Background(), budget)
	defer release()
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	input := `{"prompt":"` + strings.Repeat("a", 9<<20) + `"}`
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/images/generations/async", strings.NewReader(input)).WithContext(ctx)
	c.Request.ContentLength = -1
	body, err := httputil.ReadRequestBodyWithPrealloc(c.Request)
	require.NoError(t, err)
	require.Greater(t, cap(body), len(body))
	_, ingress := budget.Snapshot()
	require.Equal(t, int64(cap(body)), ingress)

	task, _, finish, err := newAsyncImageContext(c, body, time.Minute)
	require.NoError(t, err)
	defer finish()
	_, shared := budget.Snapshot()
	require.Equal(t, ingress, shared)
	release()
	stored, err := httputil.ReadRequestBodyWithPrealloc(task.Request)
	require.NoError(t, err)
	require.Same(t, &body[0], &stored[0])
	require.Equal(t, int64(len(input)), task.Request.ContentLength)
	limit, held := budget.Snapshot()
	t.Logf("len=%d cap=%d ingress=%d detached=%d", len(stored), cap(stored), ingress, held)
	require.Equal(t, ingress, held)
	require.ErrorIs(t, httputil.ReserveRequestBodyMemory(task.Request.Context(), limit-ingress+1), httputil.ErrRequestBodyMemoryBudget)
	finish()
	_, used := budget.Snapshot()
	require.Zero(t, used)
}

func TestAsyncImageMemoryRejectsUnfundedCapacity(t *testing.T) {
	body := make([]byte, 16, 128)
	budget := httputil.NewBodyMemoryBudget(64)
	ctx, release := httputil.WithRequestBodyMemoryBudget(context.Background(), budget)
	defer release()
	require.NoError(t, httputil.ReserveRequestBodyMemory(ctx, int64(len(body))))
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/images/generations/async", nil).WithContext(ctx)
	task, _, finish, err := newAsyncImageContext(c, body, time.Minute)
	if finish != nil {
		defer finish()
	}
	require.ErrorIs(t, err, httputil.ErrRequestBodyMemoryBudget)
	require.Nil(t, task)
	_, held := budget.Snapshot()
	require.Equal(t, int64(len(body)), held)
}
