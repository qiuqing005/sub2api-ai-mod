package service

import (
	"crypto/tls"
	"net/http"
	"net/http/httptrace"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

// Absolute offsets allow overlapping intervals (including parallel dials).
type UsageStage struct {
	Kind    string `json:"kind"`
	Attempt int64  `json:"attempt,omitempty"`
	StartMs int64  `json:"start_ms"`
	EndMs   int64  `json:"end_ms"`
	Reused  bool   `json:"reused,omitempty"`
}

type UsageTransportObservation struct {
	RawBytes  *int64 `json:"raw_bytes,omitempty"`
	WireBytes *int64 `json:"wire_bytes,omitempty"`
	Encoding  string `json:"encoding,omitempty"`
	Segmented *bool  `json:"segmented,omitempty"`
	Rust      *bool  `json:"rust,omitempty"`
}

type usageInterval struct {
	stage      UsageStage
	start, end time.Time
}

type usageTimeline struct {
	mu               sync.Mutex
	intervals        []usageInterval
	transport        *UsageTransportObservation
	transportAttempt int64
	rustScan         *bool
}

const usageTimelineKey = "usage_inspection_timeline"

func requestTimeline(c *gin.Context) *usageTimeline {
	v, _ := c.Get(usageTimelineKey)
	if existing, ok := v.(*usageTimeline); ok && existing != nil {
		return existing
	}
	t := new(usageTimeline)
	c.Set(usageTimelineKey, t)
	return t
}

func (t *usageTimeline) add(kind string, attempt int64, start, end time.Time, reused bool) {
	if t == nil || start.IsZero() || end.Before(start) || attempt > maxUsageAttemptDetails {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.intervals) < 8*maxUsageAttemptDetails {
		t.intervals = append(t.intervals, usageInterval{UsageStage{Kind: kind, Attempt: attempt, Reused: reused}, start, end})
	}
}

func observeWire(c *gin.Context, req *http.Request, raw int64, segmented *bool) {
	if c == nil || req == nil || !UsageInspectionEnabled() {
		return
	}
	encoding := strings.ToLower(strings.TrimSpace(req.Header.Get("Content-Encoding")))
	if encoding == "" {
		encoding = "identity"
	}
	wire := req.ContentLength
	obs := UsageTransportObservation{Encoding: encoding, Segmented: segmented}
	if raw > 0 {
		obs.RawBytes = &raw
	}
	if wire > 0 {
		obs.WireBytes = &wire
		if encoding == "identity" {
			obs.RawBytes = &wire
		}
	}
	// A device frame was already measured by its encoder before request construction.
	if raw <= 0 && encoding == "zstd" {
		t := requestTimeline(c)
		t.mu.Lock()
		if prior := t.transport; prior != nil && t.transportAttempt == opsContextInt64(c, OpsUpstreamAttemptCountKey)+1 &&
			prior.Encoding == encoding && prior.WireBytes != nil && *prior.WireBytes == wire {
			obs.RawBytes = prior.RawBytes
		}
		t.mu.Unlock()
	}
	RecordUsageTransport(c, obs)
}

// BeginUsageStage is called on the request goroutine at the actual work
// boundary. The returned function must be called when that operation ends.
func BeginUsageStage(c *gin.Context, kind string) func() {
	if c == nil || (!UsageInspectionEnabled() && !UsageInflightEnabled()) {
		return func() {}
	}
	start := time.Now()
	var attempt int64
	switch kind {
	case "receive", "parse":
	case "queue", "compress", "backoff":
		attempt = opsContextInt64(c, OpsUpstreamAttemptCountKey) + 1
	default:
		return func() {}
	}
	var timeline *usageTimeline
	if UsageInspectionEnabled() {
		timeline = requestTimeline(c)
	}
	updateInflight(c, func(s *UsageInflightSnapshot) { s.enterStage(kind, start) })
	return func() {
		end := time.Now()
		if timeline != nil {
			timeline.add(kind, attempt, start, end, false)
		}
		updateInflight(c, func(s *UsageInflightSnapshot) {
			if s.Stage == kind {
				s.enterStage("prepare", end)
			}
		})
	}
}

// Call before dispatch. A nil flag is different from an observed miss.
func RecordUsageTransport(c *gin.Context, observation UsageTransportObservation) {
	if c == nil || !UsageInspectionEnabled() {
		return
	}
	switch observation.Encoding {
	case "identity", "zstd", "gzip", "deflate", "br":
	default:
		observation.Encoding = ""
	}
	t := requestTimeline(c)
	attempt := opsContextInt64(c, OpsUpstreamAttemptCountKey) + 1
	t.mu.Lock()
	observation.Rust = t.rustScan
	t.transport = &observation
	t.transportAttempt = attempt
	t.mu.Unlock()
}

// Attach only to an individual generation request. Tracing the incoming
// context would mix unrelated auth and quota probes into this timeline.
func TraceUsageConnection(c *gin.Context, req *http.Request) *http.Request {
	if c == nil || req == nil {
		return req
	}
	v, _ := c.Get(UsageInflightRequestContextKey)
	observer, _ := v.(*inflightObserver)
	var t *usageTimeline
	if UsageInspectionEnabled() {
		t = requestTimeline(c)
	} else if observer == nil {
		return req
	}
	attempt := opsContextInt64(c, OpsUpstreamAttemptCountKey) + 1
	stage := func(kind string) {
		if observer != nil {
			observer.mu.Lock()
			observer.snap.enterStage(kind, time.Now())
			observer.mu.Unlock()
		}
	}
	// Callbacks may outlive Gin's pooled context. Pair concurrent connects by
	// endpoint only in memory, never include the endpoint in the snapshot.
	var mu sync.Mutex
	starts := make(map[string]time.Time)
	begin := func(key string) {
		mu.Lock()
		starts[key] = time.Now()
		mu.Unlock()
	}
	finish := func(key, kind string, reused bool) {
		mu.Lock()
		start := starts[key]
		delete(starts, key)
		mu.Unlock()
		t.add(kind, attempt, start, time.Now(), reused)
	}
	trace := &httptrace.ClientTrace{
		GetConn:  func(string) { stage("connect"); begin("connect") },
		GotConn:  func(info httptrace.GotConnInfo) { finish("connect", "connect", info.Reused); stage("send") },
		DNSStart: func(httptrace.DNSStartInfo) { begin("dns") },
		DNSDone:  func(httptrace.DNSDoneInfo) { finish("dns", "dns", false) },
		ConnectStart: func(network, addr string) {
			if network == "tcp" || network == "tcp4" || network == "tcp6" {
				begin(network + ":" + addr)
			}
		},
		ConnectDone:       func(network, addr string, _ error) { finish(network+":"+addr, "tcp", false) },
		TLSHandshakeStart: func() { begin("tls") },
		TLSHandshakeDone:  func(tls.ConnectionState, error) { finish("tls", "tls", false) },
		WroteRequest: func(info httptrace.WroteRequestInfo) {
			if info.Err == nil {
				begin("wait")
				stage("wait")
			}
		},
		GotFirstResponseByte: func() { finish("wait", "wait", false) },
	}
	stage("connect")
	return req.WithContext(httptrace.WithClientTrace(req.Context(), trace))
}

func snapshotUsageStages(c *gin.Context, started time.Time, metrics *TrafficConnectionMetrics) {
	v, _ := c.Get(usageTimelineKey)
	t, _ := v.(*usageTimeline)
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if metrics.Attempts != nil && *metrics.Attempts == t.transportAttempt {
		metrics.Transport = t.transport
	}
	for _, interval := range t.intervals {
		if interval.start.Before(started) {
			continue
		}
		stage := interval.stage
		stage.StartMs, stage.EndMs = interval.start.Sub(started).Milliseconds(), interval.end.Sub(started).Milliseconds()
		metrics.Stages = append(metrics.Stages, stage)
	}
}
