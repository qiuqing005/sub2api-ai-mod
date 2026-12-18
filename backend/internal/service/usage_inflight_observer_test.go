package service

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type stalledInflightStore struct {
	UsageInflightStore
	written chan UsageInflightSnapshot
	release chan struct{}
	deleted chan string
}

func TestUsageInflightDrainRemainsVisibleAndIsDeleted(t *testing.T) {
	store := &stalledInflightStore{written: make(chan UsageInflightSnapshot, 8), release: make(chan struct{}), deleted: make(chan string, 1)}
	close(store.release)
	parent, cancel := context.WithCancel(context.Background())
	o := startInflightObserver(parent, store, UsageInflightSnapshot{RequestID: "drain", UserID: 1}, time.Millisecond, time.Hour)
	defer o.Stop()
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Set(UsageInflightRequestContextKey, o)
	_, drain := WithNonStreamDisconnectDrain(parent, time.Second)
	defer drain.Stop()
	EnableUsageInflightDrain(c, drain)
	select {
	case row := <-store.written:
		require.Nil(t, row.DisconnectedAt)
	case <-time.After(time.Second):
		t.Fatal("initial snapshot missing")
	}
	cancel()
	require.True(t, drain.Begin())
	select {
	case row := <-store.written:
		require.NotNil(t, row.DisconnectedAt)
		at, ok := drain.DisconnectedAt()
		require.True(t, ok)
		require.Equal(t, at, *row.DisconnectedAt)
	case <-time.After(time.Second):
		t.Fatal("disconnect snapshot missing")
	}
	select {
	case <-store.deleted:
		t.Fatal("deleted while handler still draining")
	default:
	}
	drain.End()
	drain.Stop()
	select {
	case key := <-store.deleted:
		require.Equal(t, "drain", key)
	case <-time.After(time.Second):
		t.Fatal("snapshot not cleaned up")
	}
}

func TestUsageInflightWithoutDrainFollowsClient(t *testing.T) {
	store := &stalledInflightStore{written: make(chan UsageInflightSnapshot, 1), release: make(chan struct{}), deleted: make(chan string, 1)}
	client, cancel := context.WithCancel(context.Background())
	defer cancel()
	o := startInflightObserver(client, store, UsageInflightSnapshot{RequestID: "online", UserID: 1}, 0, time.Hour)
	defer o.Stop()
	select {
	case <-store.written:
	case <-time.After(time.Second):
		t.Fatal("initial save never started")
	}
	cancel()
	select {
	case key := <-store.deleted:
		require.Equal(t, "online", key)
	case <-time.After(time.Second):
		t.Fatal("disconnect did not clean up the ordinary inflight entry")
	}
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
