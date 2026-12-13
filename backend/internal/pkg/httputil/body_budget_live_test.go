package httputil

import (
	"context"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestBodyBudgetLiveChanges(t *testing.T) {
	b := NewBodyMemoryBudget(100)
	open := func() (context.Context, func()) {
		return WithRequestBodyMemoryBudget(context.Background(), b)
	}
	old, done := open()
	require.NoError(t, ReserveRequestBodyMemory(old, 75))
	b.SetLimit(20)
	child, release := WithRequestBodyMemoryScope(old)
	require.NoError(t, ReserveRequestBodyMemory(child, 25))
	fresh, finish := open()
	require.ErrorIs(t, ReserveRequestBodyMemory(fresh, 1), ErrRequestBodyMemoryBudget)
	done()
	release()
	require.NoError(t, ReserveRequestBodyMemory(fresh, 20))
	b.SetLimit(0)
	off, free := open()
	require.NoError(t, ReserveRequestBodyMemory(off, 200))
	b.SetLimit(100)
	on, end := open()
	require.ErrorIs(t, ReserveRequestBodyMemory(on, 1), ErrRequestBodyMemoryBudget)
	free()
	require.NoError(t, ReserveRequestBodyMemory(on, 80))
	finish()
	end()
	limit, used := b.Snapshot()
	require.EqualValues(t, 100, limit)
	require.Zero(t, used)
}

func TestBodyBudgetConcurrentReconfiguration(t *testing.T) {
	b := NewBodyMemoryBudget(10)
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Go(func() {
			for j := range 200 {
				b.SetLimit(int64((i+j)%3) * 50)
				ctx, done := WithRequestBodyMemoryBudget(context.Background(), b)
				_ = ReserveRequestBodyMemory(ctx, 40)
				done()
				done()
			}
		})
	}
	wg.Wait()
	_, used := b.Snapshot()
	require.Zero(t, used)
}
