package service

import (
	"context"
	"sync"
	"time"
)

// 非流式请求在客户端断开后的上游续跑（后台等待）。
//
// New API 这类上游不绑定下游连接：非流式请求一旦发出，即使网关取消请求，上游仍会
// 跑完并计费。若客户端断开时连带取消上游请求，网关拿不到用量，这次请求就不会
// 计入用量记录。开启后，非流式上游请求与客户端 context 解绑，客户端断开后最多再等
// Timeout，拿到响应即照常解析用量并计费（响应写不回客户端无妨）。
//
// 只有显式调用 WithNonStreamDisconnectDrain 的入口（Anthropic 网关 handler）才会开启；
// 开启方同时负责在后台等待期间持有并发名额。未开启的路径行为不变。

type nonStreamDisconnectDrainKey struct{}

// An explicit disabled policy keeps forced-SSE and delegated attempts bound to
// the non-streaming client. Unmanaged callers retain their usual stream policy.
type nonStreamDrainPolicy struct{ drain *NonStreamDisconnectDrain }

func WithNonStreamDrainDisabled(ctx context.Context) context.Context {
	return context.WithValue(ctx, nonStreamDisconnectDrainKey{}, nonStreamDrainPolicy{})
}

func nonStreamDrainPolicyFromContext(ctx context.Context) (*NonStreamDisconnectDrain, bool) {
	if ctx == nil {
		return nil, false
	}
	policy, managed := ctx.Value(nonStreamDisconnectDrainKey{}).(nonStreamDrainPolicy)
	return policy.drain, managed
}

type nonStreamDrainState uint8

const (
	drainPending nonStreamDrainState = iota
	drainActive
	drainReleased // The body closed before the handler decided whether to submit usage.
	drainCompleted
	drainUnbilled
	drainTimedOut
	drainRejected
	drainStopped
)

// NonStreamDisconnectDrain 记录一次非流式请求的后台等待策略与客户端断开时刻。
type NonStreamDisconnectDrain struct {
	// Timeout 客户端断开后继续等待上游的总时长上限。
	Timeout time.Duration
	// BufferedUpstream is set before forwarding if an adapter can buffer an
	// upstream stream into a single non-streaming client response.
	BufferedUpstream bool

	client   context.Context
	lifetime context.Context
	cancel   context.CancelFunc
	stop     func() bool

	mu             sync.Mutex
	state          nonStreamDrainState
	disconnectedAt time.Time
	limit          func() int
	observer       *inflightObserver
}

// NonStreamDrainSnapshot counts drain outcomes in this process. Completed
// records entry into the usage path, not a successful charge.
type NonStreamDrainSnapshot struct {
	Active    int64  `json:"active"`
	Completed uint64 `json:"completed"`
	Unbilled  uint64 `json:"unbilled"`
	TimedOut  uint64 `json:"timed_out"`
	Rejected  uint64 `json:"rejected"`
}

var nonStreamDrainCounters struct {
	sync.Mutex
	NonStreamDrainSnapshot
}

func NonStreamDrainStats() NonStreamDrainSnapshot {
	nonStreamDrainCounters.Lock()
	defer nonStreamDrainCounters.Unlock()
	return nonStreamDrainCounters.NonStreamDrainSnapshot
}

// SetRuntimeLimit sets the limit consulted when an in-flight attempt disconnects.
func (d *NonStreamDisconnectDrain) SetRuntimeLimit(limit func() int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.state == drainPending {
		d.limit = limit
	}
}

func (d *NonStreamDisconnectDrain) Begin() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.state != drainPending || d.client == nil || d.client.Err() == nil {
		return false
	}
	d.recordDisconnectLocked()
	limit := 0
	if d.limit != nil {
		limit = d.limit()
	}
	nonStreamDrainCounters.Lock()
	if limit > 0 && nonStreamDrainCounters.Active >= int64(limit) {
		d.state = drainRejected
		nonStreamDrainCounters.Rejected++
		nonStreamDrainCounters.Unlock()
		return false
	}
	d.state = drainActive
	nonStreamDrainCounters.Active++
	nonStreamDrainCounters.Unlock()
	if d.observer != nil {
		d.observer.markDisconnected(d.disconnectedAt)
	}
	return true
}

// Hold d.mu before the counters lock. A terminal transition can also release
// capacity when cancellation wins the race with response-body close.
func (d *NonStreamDisconnectDrain) transitionLocked(next nonStreamDrainState) {
	nonStreamDrainCounters.Lock()
	defer nonStreamDrainCounters.Unlock()
	if d.state == drainActive {
		nonStreamDrainCounters.Active--
	}
	d.state = next
	switch next {
	case drainCompleted:
		nonStreamDrainCounters.Completed++
	case drainUnbilled:
		nonStreamDrainCounters.Unbilled++
	case drainTimedOut:
		nonStreamDrainCounters.TimedOut++
	}
}

func (d *NonStreamDisconnectDrain) End() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.state == drainActive {
		d.transitionLocked(drainReleased)
	}
}

func (d *NonStreamDisconnectDrain) TimedOut() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.state == drainActive {
		d.transitionLocked(drainTimedOut)
	}
}

// MarkBilling records entry into usage billing, not successful charging.
func (d *NonStreamDisconnectDrain) MarkBilling() bool {
	if d == nil {
		return false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.state != drainActive && d.state != drainReleased {
		return false
	}
	d.transitionLocked(drainCompleted)
	return true
}

// CancellationReason reports only cancellations initiated by the drain policy.
func (d *NonStreamDisconnectDrain) CancellationReason() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	switch d.state {
	case drainRejected:
		return "drain_rejected"
	case drainTimedOut:
		return "drain_timeout"
	default:
		return ""
	}
}

// WithNonStreamDisconnectDrain 为非流式请求开启客户端断开后的上游续跑。timeout<=0 时
// 不开启并返回 (ctx, nil)。返回的 ctx 保留原有取消语义，仅附带策略；调用方须在请求
// 结束时调用 Stop 回收断开监听。
func WithNonStreamDisconnectDrain(ctx context.Context, timeout time.Duration) (context.Context, *NonStreamDisconnectDrain) {
	if ctx == nil || timeout <= 0 {
		return ctx, nil
	}
	lifetime, cancel := context.WithCancel(context.Background())
	drain := &NonStreamDisconnectDrain{Timeout: timeout, client: ctx, lifetime: lifetime, cancel: cancel}
	drain.stop = context.AfterFunc(ctx, func() {
		drain.mu.Lock()
		defer drain.mu.Unlock()
		drain.recordDisconnectLocked()
	})
	return context.WithValue(ctx, nonStreamDisconnectDrainKey{}, nonStreamDrainPolicy{drain: drain}), drain
}

// NonStreamDisconnectDrainFromContext 取出请求开启的非流式续跑策略；未开启返回 nil。
func NonStreamDisconnectDrainFromContext(ctx context.Context) *NonStreamDisconnectDrain {
	drain, _ := nonStreamDrainPolicyFromContext(ctx)
	return drain
}

// DisconnectedAt 返回客户端断开的时刻；尚未断开返回 false。
func (d *NonStreamDisconnectDrain) DisconnectedAt() (time.Time, bool) {
	if d == nil {
		return time.Time{}, false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.client != nil && d.client.Err() != nil {
		d.recordDisconnectLocked()
	}
	return d.disconnectedAt, !d.disconnectedAt.IsZero()
}

func (d *NonStreamDisconnectDrain) recordDisconnectLocked() {
	if d.disconnectedAt.IsZero() && d.state != drainStopped {
		d.disconnectedAt = time.Now()
	}
}

// Stop 回收断开监听、未关闭的上游尝试和续跑名额（幂等）。
func (d *NonStreamDisconnectDrain) Stop() {
	if d == nil {
		return
	}
	d.mu.Lock()
	switch d.state {
	case drainPending:
		d.state = drainStopped
	case drainActive, drainReleased:
		d.transitionLocked(drainUnbilled)
	}
	observer := d.observer
	d.limit, d.observer = nil, nil
	d.mu.Unlock()
	if d.stop != nil {
		d.stop()
		d.cancel()
	}
	if observer != nil {
		observer.Stop()
	}
}
