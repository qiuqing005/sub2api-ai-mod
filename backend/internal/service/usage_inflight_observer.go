package service

import (
	"context"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

type inflightObserver struct {
	mu         sync.Mutex
	snap       UsageInflightSnapshot
	cancel     context.CancelFunc
	stopParent func() bool
	wake       chan struct{}
}

func (o *inflightObserver) Stop() {
	if o.stopParent != nil {
		o.stopParent()
	}
	o.cancel()
}

func startInflightObserver(parent context.Context, store UsageInflightStore, snap UsageInflightSnapshot, delay, interval time.Duration) *inflightObserver {
	ctx, cancel := context.WithCancel(context.WithoutCancel(parent))
	o := &inflightObserver{snap: snap, cancel: cancel, wake: make(chan struct{}, 1)}
	o.stopParent = context.AfterFunc(parent, cancel)
	// One worker owns all store writes for this request. It never reads Gin's
	// pooled request or response writer, and never holds mu while waiting on IO.
	go func() {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		published := false
		for {
			select {
			case <-ctx.Done():
				if published {
					delCtx, done := context.WithTimeout(context.Background(), 200*time.Millisecond)
					_ = store.Delete(delCtx, snap.UserID, snap.RequestID)
					done()
				}
				return
			case <-o.wake:
				timer.Stop()
			case <-timer.C:
			}
			if ctx.Err() != nil {
				continue
			}
			o.mu.Lock()
			row := o.snap
			o.mu.Unlock()
			row.UpdatedAt = time.Now()
			saveCtx, done := context.WithTimeout(ctx, 200*time.Millisecond)
			_ = store.Save(saveCtx, row)
			done()
			published = true
			timer.Reset(interval)
		}
	}()
	return o
}

// EnableUsageInflightDrain transfers cleanup to the handler before forwarding.
// Only the observer is retained, never Gin's pooled context.
func EnableUsageInflightDrain(c *gin.Context, drain *NonStreamDisconnectDrain) {
	if c == nil || drain == nil {
		return
	}
	v, ok := c.Get(UsageInflightRequestContextKey)
	if !ok {
		return
	}
	o, ok := v.(*inflightObserver)
	if !ok || o == nil {
		return
	}
	drain.mu.Lock()
	defer drain.mu.Unlock()
	if drain.state == drainPending && o.stopParent() {
		drain.observer = o
	}
}

func (o *inflightObserver) markDisconnected(at time.Time) {
	o.mu.Lock()
	o.snap.DisconnectedAt = &at
	o.snap.Stage, o.snap.StageStartedAt = "drain", &at
	o.mu.Unlock()
	select {
	case o.wake <- struct{}{}:
	default:
	}
}

func ObserveUsageInflight(c *gin.Context, snap UsageInflightSnapshot) func() {
	store := currentUsageInflightStore()
	if store == nil || snap.RequestID == "" || snap.UserID <= 0 {
		return func() {}
	}
	snap.StartedAt = time.Now()
	snap.Stage, snap.StageStartedAt = "receive", &snap.StartedAt
	o := startInflightObserver(c.Request.Context(), store, snap, time.Second, 3*time.Second)
	c.Set(UsageInflightRequestContextKey, o)
	return o.Stop
}

func updateInflight(c *gin.Context, fn func(*UsageInflightSnapshot)) {
	if c == nil {
		return
	}
	v, ok := c.Get(UsageInflightRequestContextKey)
	if !ok {
		return
	}
	if o, ok := v.(*inflightObserver); ok {
		o.mu.Lock()
		defer o.mu.Unlock()
		fn(&o.snap)
	}
}

func RecordInflightModel(c *gin.Context, model string, stream bool) {
	updateInflight(c, func(s *UsageInflightSnapshot) {
		s.Model, s.Stream = model, stream
		if model != "" && (s.Stage == "receive" || s.Stage == "parse") {
			s.enterStage("schedule", time.Now())
		}
	})
}

func RecordInflightAccount(c *gin.Context, id int64) {
	updateInflight(c, func(s *UsageInflightSnapshot) {
		s.AccountID = id
		if id > 0 {
			s.enterStage("prepare", time.Now())
		}
	})
}

func (s *UsageInflightSnapshot) enterStage(stage string, at time.Time) {
	if s.DisconnectedAt != nil || s.Stage == stage || (s.FirstTokenMs != nil && stage != "output") {
		return
	}
	s.Stage, s.StageStartedAt = stage, &at
}

func RecordInflightReservation(c *gin.Context, amount float64) {
	updateInflight(c, func(s *UsageInflightSnapshot) { s.ReservedAmount = amount })
}

func recordInflightVisible(c *gin.Context) {
	updateInflight(c, func(s *UsageInflightSnapshot) {
		if s.FirstTokenMs == nil {
			at := time.Now()
			ms := int(at.Sub(s.StartedAt).Milliseconds())
			s.FirstTokenMs = &ms
			s.enterStage("output", at)
		}
	})
}

func recordInflightTokens(c *gin.Context, in, out int) {
	updateInflight(c, func(s *UsageInflightSnapshot) {
		s.InputTokens, s.OutputTokens = in, out
		s.TokensReported = true
	})
}
