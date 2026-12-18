package httputil

import (
	"context"
	"sync"
	"time"
)

const DefaultUpstreamDrainTimeout = 180 * time.Second

type upstreamDrainKey struct{}
type upstreamDrainPolicy struct {
	client   context.Context
	timeout  time.Duration
	hooks    UpstreamDrainHooks
	lifetime context.Context
}

// UpstreamDrainHooks applies only to explicitly opted-in attempts.
type UpstreamDrainHooks interface {
	Begin() bool
	End()
	TimedOut()
}

// WithUpstreamDrainHooks binds the detached attempt to its handler's lifetime.
// Finishing the handler aborts the attempt even if the response was never closed.
func WithUpstreamDrainHooks(ctx context.Context, hooks UpstreamDrainHooks, lifetime context.Context) context.Context {
	policy, ok := ctx.Value(upstreamDrainKey{}).(upstreamDrainPolicy)
	if !ok {
		return ctx
	}
	policy.hooks = hooks
	policy.lifetime = lifetime
	return context.WithValue(ctx, upstreamDrainKey{}, policy)
}

// DetachUpstreamContext keeps billing reads alive after the client leaves. It
// records the original cancellation signal without starting a timer or changing
// existing construction-time release semantics. The transport owns the actual
// attempt lifetime and installs the bounded drain when sending the request.
func DetachUpstreamContext(ctx context.Context, timeout ...time.Duration) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	policy := upstreamDrainPolicy{client: ctx}
	if previous, ok := ctx.Value(upstreamDrainKey{}).(upstreamDrainPolicy); ok {
		policy = previous
	}
	if len(timeout) > 0 && timeout[0] > 0 {
		policy.timeout = timeout[0]
	}
	return context.WithValue(context.WithoutCancel(ctx), upstreamDrainKey{}, policy)
}

// NewUpstreamAttemptContext starts a total drain budget when the original client
// context is cancelled. Incoming bytes do not extend this budget. Until then the
// request may stream for arbitrarily long, and late usage remains readable
// throughout the drain window. release must run on error or response-body close.
func NewUpstreamAttemptContext(parent context.Context, defaultTimeout time.Duration) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(parent)
	policy, ok := parent.Value(upstreamDrainKey{}).(upstreamDrainPolicy)
	if !ok || (policy.client.Done() == nil && policy.lifetime == nil) {
		return ctx, cancel
	}
	// A new attempt after disconnect must never start a retry.
	if ctx.Err() != nil || (policy.hooks != nil && policy.client.Err() != nil) ||
		(policy.lifetime != nil && policy.lifetime.Err() != nil) {
		cancel()
		return ctx, cancel
	}
	timeout := policy.timeout
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	if timeout <= 0 {
		timeout = DefaultUpstreamDrainTimeout
	}
	var mu sync.Mutex
	var timer *time.Timer
	var stopClient, stopLifetime, stopParent func() bool
	var active, closed bool
	finishLocked := func(expired bool) {
		if closed {
			return
		}
		closed = true
		stopClient()
		if stopLifetime != nil {
			stopLifetime()
		}
		if stopParent != nil {
			stopParent()
		}
		if timer != nil {
			timer.Stop()
		}
		if active {
			if expired && ctx.Err() == nil {
				policy.hooks.TimedOut()
			}
			policy.hooks.End()
		}
		cancel()
	}
	release := func() {
		mu.Lock()
		defer mu.Unlock()
		finishLocked(false)
	}

	// An already-cancelled context can schedule its callback immediately.
	// Publish all stop functions before any callback can finish the attempt.
	mu.Lock()
	stopClient = context.AfterFunc(policy.client, func() {
		deadline := time.Now().Add(timeout)
		mu.Lock()
		defer mu.Unlock()
		if closed || ctx.Err() != nil {
			return
		}
		if policy.hooks != nil {
			if !policy.hooks.Begin() {
				finishLocked(false)
				return
			}
			active = true
		}
		timer = time.AfterFunc(time.Until(deadline), func() {
			mu.Lock()
			defer mu.Unlock()
			finishLocked(true)
		})
	})
	if policy.lifetime != nil {
		stopLifetime = context.AfterFunc(policy.lifetime, release)
	}
	if parent.Done() != nil {
		stopParent = context.AfterFunc(parent, release)
	}
	mu.Unlock()
	return ctx, release
}
