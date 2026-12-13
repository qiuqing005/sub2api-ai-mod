package service

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type stalledInflightStore struct {
	UsageInflightStore
	written chan UsageInflightSnapshot
	release chan struct{}
	deleted chan string
}

func (s *stalledInflightStore) Save(ctx context.Context, snap UsageInflightSnapshot) error {
	s.written <- snap
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-s.release:
		return nil
	}
}

func (s *stalledInflightStore) Delete(_ context.Context, _ int64, key string) error {
	s.deleted <- key
	return nil
}

func TestUsageInflightCompletionWhileTelemetryStalled(t *testing.T) {
	store := &stalledInflightStore{written: make(chan UsageInflightSnapshot, 2), release: make(chan struct{}), deleted: make(chan string, 1)}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tracker := startInflightObserver(ctx, store, UsageInflightSnapshot{RequestID: "client-1", UserID: 1}, time.Millisecond, time.Hour)
	select {
	case row := <-store.written:
		require.Equal(t, "client-1", row.RequestID)
		require.Nil(t, row.FirstTokenMs, "publishing a heartbeat is not a model output")
	case <-time.After(time.Second):
		t.Fatal("active request was never visible")
	}
	returned := make(chan struct{})
	go func() { tracker.Stop(); close(returned) }()
	select {
	case <-returned:
	case <-time.After(100 * time.Millisecond):
		t.Fatal("request completion waited for the metrics store")
	}
	close(store.release)
	select {
	case <-store.deleted:
	case <-time.After(time.Second):
		t.Fatal("completion was not applied after a stalled save")
	}
}
