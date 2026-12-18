package httputil

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

type drainTestHooks struct {
	active   atomic.Int32
	timeouts atomic.Int32
}

func (h *drainTestHooks) Begin() bool { h.active.Add(1); return true }
func (h *drainTestHooks) End()        { h.active.Add(-1) }
func (h *drainTestHooks) TimedOut()   { h.timeouts.Add(1) }

func TestUpstreamDrainCancellationAndTimeoutReleaseWithoutBodyClose(t *testing.T) {
	for _, reason := range []string{"timeout", "handler", "parent", "body"} {
		t.Run(reason, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				client, disconnect := context.WithCancel(context.Background())
				owner, stop := context.WithCancel(context.Background())
				defer stop()
				hooks := &drainTestHooks{}
				detached := WithUpstreamDrainHooks(DetachUpstreamContext(client, time.Minute), hooks, owner)
				parent, cancel := context.WithCancel(DetachUpstreamContext(detached))
				defer cancel()
				attempt, release := NewUpstreamAttemptContext(parent, time.Hour)
				defer release()
				time.Sleep(time.Hour)
				require.NoError(t, attempt.Err())
				disconnect()
				synctest.Wait()
				require.Equal(t, int32(1), hooks.active.Load())
				time.Sleep(time.Minute - time.Millisecond)
				require.NoError(t, attempt.Err())
				var timeouts int32
				switch reason {
				case "timeout":
					time.Sleep(time.Millisecond)
					timeouts = 1
				case "handler":
					stop()
				case "parent":
					cancel()
				case "body":
					release()
				}
				synctest.Wait()
				require.ErrorIs(t, attempt.Err(), context.Canceled)
				require.Zero(t, hooks.active.Load())
				time.Sleep(time.Hour)
				release()
				require.Zero(t, hooks.active.Load())
				require.Equal(t, timeouts, hooks.timeouts.Load())
			})
		})
	}
}

func TestUpstreamDrainConcurrentDisconnectAndRelease(t *testing.T) {
	for i := 0; i < 200; i++ {
		client, cancel := context.WithCancel(context.Background())
		hooks := &drainTestHooks{}
		parent := WithUpstreamDrainHooks(DetachUpstreamContext(client), hooks, nil)
		_, release := NewUpstreamAttemptContext(parent, time.Second)
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); cancel() }()
		go func() { defer wg.Done(); release() }()
		wg.Wait()
		release()
		require.Equal(t, int32(0), hooks.active.Load())
	}
}

func TestUpstreamDrainStartsOnlyAfterClientCancellation(t *testing.T) {
	client, cancelClient := context.WithCancel(context.Background())
	defer cancelClient()
	upstream, release := NewUpstreamAttemptContext(DetachUpstreamContext(client), 30*time.Millisecond)
	defer release()
	time.Sleep(60 * time.Millisecond)
	require.NoError(t, upstream.Err())
	cancelClient()
	select {
	case <-upstream.Done():
		t.Fatal("cancelled before late usage drain window")
	case <-time.After(10 * time.Millisecond):
	}
	select {
	case <-upstream.Done():
		require.ErrorIs(t, upstream.Err(), context.Canceled)
	case <-time.After(time.Second):
		t.Fatal("drain exceeded total budget")
	}
}

func TestUpstreamDrainOverrideAndNestedDetachKeepOriginalSignal(t *testing.T) {
	client, cancelClient := context.WithCancel(context.Background())
	parent := DetachUpstreamContext(DetachUpstreamContext(client, 20*time.Millisecond))
	upstream, release := NewUpstreamAttemptContext(parent, time.Second)
	defer release()
	cancelClient()
	select {
	case <-upstream.Done():
	case <-time.After(200 * time.Millisecond):
		t.Fatal("nested detach lost original cancellation or override")
	}
}

func TestUpstreamDrainReleaseDoesNotCancelCaller(t *testing.T) {
	client, cancelClient := context.WithCancel(context.Background())
	defer cancelClient()
	upstream, release := NewUpstreamAttemptContext(DetachUpstreamContext(client), time.Second)
	release()
	release()
	require.ErrorIs(t, upstream.Err(), context.Canceled)
	require.NoError(t, client.Err())
	cancelClient()
}
