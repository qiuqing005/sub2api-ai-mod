package service

import (
	"context"
	"fmt"
	"math"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type pagingInflightStore struct {
	UsageInflightStore
	rows []UsageInflightSnapshot
}

func (s *pagingInflightStore) ListAll(context.Context) ([]UsageInflightSnapshot, error) {
	return slices.Clone(s.rows), nil
}

func (s *pagingInflightStore) ListUser(context.Context, int64) ([]UsageInflightSnapshot, error) {
	return slices.Clone(s.rows), nil
}

func TestInflightDisabledQueryIsNotAnEmptyMeasurement(t *testing.T) {
	old := runtimeExtensions.Swap(&ExtensionFlags{extLiveUsage: false})
	t.Cleanup(func() { runtimeExtensions.Store(old) })
	for _, countOnly := range []bool{true, false} {
		_, _, err := QueryUsageInflight(t.Context(), 1, 1, UsageInflightFilter{CountOnly: countOnly})
		require.Error(t, err)
	}
}

func TestInflightFilterBeforePagination(t *testing.T) {
	store := &pagingInflightStore{}
	for i := range 40 {
		store.rows = append(store.rows, UsageInflightSnapshot{
			RequestID: fmt.Sprint(i), UserID: int64(1 + i%2), APIKeyID: 2, GroupID: 3, AccountID: 4,
			Model: "demo", StartedAt: time.Unix(int64(i), 0), Stream: true, WebSocket: i >= 30,
		})
	}
	old := currentUsageInflightStore()
	SetUsageInflightStore(store)
	t.Cleanup(func() { SetUsageInflightStore(old) })
	f := UsageInflightFilter{APIKeyID: 2, GroupID: 3, AccountID: 4, Model: "demo", PageSize: 12, RequestType: "stream", OldestFirst: true}
	rows, total, err := QueryUsageInflight(t.Context(), 1, 1, f)
	require.NoError(t, err)
	require.Equal(t, 15, total)
	require.Len(t, rows, 12)
	require.Equal(t, "0", rows[0].RequestID)
	require.Equal(t, "22", rows[11].RequestID)
	f.RequestID = "client:28"
	rows, total, err = QueryUsageInflight(t.Context(), 1, 1, f)
	require.NoError(t, err)
	require.Equal(t, 1, total)
	require.Equal(t, "28", rows[0].RequestID)
	f.AccountID = 44
	rows, _, err = QueryUsageInflight(t.Context(), 1, 1, f)
	require.NoError(t, err)
	require.Empty(t, rows)
}

func TestInflightPagesIndependentOfRedisIterationOrder(t *testing.T) {
	now := time.Now()
	store := &pagingInflightStore{}
	for i := range 20 {
		store.rows = append(store.rows, UsageInflightSnapshot{RequestID: fmt.Sprint(i), UserID: 1, StartedAt: now})
	}
	store.rows = append(store.rows, UsageInflightSnapshot{UserID: 2, RequestID: "0", StartedAt: now})
	old := currentUsageInflightStore()
	SetUsageInflightStore(store)
	t.Cleanup(func() { SetUsageInflightStore(old) })
	first, total, err := ListUsageInflightPage(t.Context(), 0, 1)
	require.NoError(t, err)
	require.Equal(t, 21, total)
	require.Len(t, first, 10)
	slices.Reverse(store.rows)
	second, _, err := ListUsageInflightPage(t.Context(), 0, 2)
	require.NoError(t, err)
	require.Len(t, second, 10)
	seen := map[string]bool{}
	for _, page := range [][]UsageInflightSnapshot{first, second} {
		for _, row := range page {
			key := fmt.Sprintf("%d/%s", row.UserID, row.RequestID)
			require.False(t, seen[key], "duplicate across pages: %s", key)
			seen[key] = true
		}
	}
	mine, mineTotal, err := ListUsageInflightPage(t.Context(), 2, 1)
	require.NoError(t, err)
	require.Equal(t, 1, mineTotal)
	require.Len(t, mine, 1)
	require.EqualValues(t, 2, mine[0].UserID)
	last, total, err := ListUsageInflightPage(t.Context(), 0, 3)
	require.NoError(t, err)
	require.Len(t, last, 1)
	require.Equal(t, 21, total)
	empty, _, err := ListUsageInflightPage(t.Context(), 0, math.MaxInt)
	require.NoError(t, err)
	require.Empty(t, empty)
}
