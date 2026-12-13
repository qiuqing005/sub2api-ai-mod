package service

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

const (
	OpsSlowRequestBodyLimit = 2 * 1024 * 1024
	opsSlowCompressedLimit  = 256 * 1024
	opsSlowQueueBytesLimit  = 16 * 1024 * 1024
	OpsSlowRequestTraceKey  = "ops_slow_request_trace"
)

var ErrSlowRequestDiagnosticNotFound = infraerrors.NotFound("SLOW_REQUEST_DIAGNOSTIC_NOT_FOUND", "Slow request diagnostic not found or expired")

// Bodies never enter general logs or usage DTOs. Only the admin drilldown reads them.
type OpsSlowRequestDiagnostic struct {
	ID              int64           `json:"id"`
	RequestID       string          `json:"request_id"`
	ClientRequestID string          `json:"client_request_id"`
	CreatedAt       time.Time       `json:"created_at"`
	ExpiresAt       time.Time       `json:"expires_at"`
	BodyBytes       int64           `json:"body_bytes"`
	BodyStatus      string          `json:"body_status"`
	BodyGZIP        []byte          `json:"-"`
	Metadata        json.RawMessage `json:"metadata"`
	RequestBody     json.RawMessage `json:"request_body,omitempty"`
}

type OpsSlowRequestRepository interface {
	InsertSlowRequestDiagnostic(context.Context, *OpsSlowRequestDiagnostic) error
	GetSlowRequestDiagnostic(context.Context, string) (*OpsSlowRequestDiagnostic, error)
	CleanupSlowRequestDiagnostics(context.Context) error
}

type OpsSlowRequestTrace struct {
	Started         time.Time      `json:"-"`
	ClientStream    bool           `json:"client_stream"`
	Upstream        map[string]any `json:"upstream,omitempty"`
	EventCounts     map[string]int `json:"upstream_event_counts,omitempty"`
	FirstEventMs    *int64         `json:"first_event_ms,omitempty"`
	FirstThinkingMs *int64         `json:"first_thinking_ms,omitempty"`
	FirstTextMs     *int64         `json:"first_text_ms,omitempty"`
	FirstToolMs     *int64         `json:"first_tool_ms,omitempty"`
	StopReason      string         `json:"stop_reason,omitempty"`
}

func opsSlowTrace(c *gin.Context) *OpsSlowRequestTrace {
	if c == nil {
		return nil
	}
	value, _ := c.Get(OpsSlowRequestTraceKey)
	trace, _ := value.(*OpsSlowRequestTrace)
	return trace
}

func RecordOpsSlowUpstreamOptions(c *gin.Context, body []byte, clientStream bool) {
	trace := opsSlowTrace(c)
	if trace == nil {
		return
	}
	trace.ClientStream = clientStream
	trace.Upstream = map[string]any{
		"model":            truncateUTF8(gjson.GetBytes(body, "model").String(), 200),
		"stream":           gjson.GetBytes(body, "stream").Bool(),
		"effort":           truncateUTF8(gjson.GetBytes(body, "output_config.effort").String(), 32),
		"thinking_type":    truncateUTF8(gjson.GetBytes(body, "thinking.type").String(), 32),
		"thinking_display": truncateUTF8(gjson.GetBytes(body, "thinking.display").String(), 32),
		"max_tokens":       gjson.GetBytes(body, "max_tokens").Int(),
		"body_bytes":       len(body),
	}
}

func RecordOpsSlowAnthropicEvent(c *gin.Context, event *apicompat.AnthropicStreamEvent) {
	trace := opsSlowTrace(c)
	if trace == nil || event == nil {
		return
	}
	at := time.Since(trace.Started).Milliseconds()
	setFirst := func(dst **int64) {
		if *dst == nil {
			v := at
			*dst = &v
		}
	}
	setFirst(&trace.FirstEventMs)
	kind := event.Type
	if event.Delta != nil && event.Delta.Type != "" {
		kind += ":" + event.Delta.Type
	}
	if trace.EventCounts == nil {
		trace.EventCounts = make(map[string]int)
	}
	if len(kind) <= 80 && (len(trace.EventCounts) < 32 || trace.EventCounts[kind] > 0) {
		trace.EventCounts[kind]++
	}
	if event.Delta != nil {
		if event.Delta.Thinking != "" {
			setFirst(&trace.FirstThinkingMs)
		}
		if event.Delta.Text != "" {
			setFirst(&trace.FirstTextMs)
		}
		if event.Delta.PartialJSON != "" {
			setFirst(&trace.FirstToolMs)
		}
		if event.Delta.StopReason != "" {
			trace.StopReason = truncateUTF8(event.Delta.StopReason, 80)
		}
	}
	if b := event.ContentBlock; b != nil {
		if b.Thinking != "" {
			setFirst(&trace.FirstThinkingMs)
		}
		if b.Text != "" {
			setFirst(&trace.FirstTextMs)
		}
		if b.Type == "tool_use" || b.Type == "server_tool_use" {
			setFirst(&trace.FirstToolMs)
		}
	}
}

func OpsSlowRequestTimings(c *gin.Context) map[string]int64 {
	out := make(map[string]int64)
	for _, key := range []string{OpsAuthLatencyMsKey, OpsRoutingLatencyMsKey, OpsPreUpstreamLatencyMsKey,
		OpsUpstreamLatencyMsKey, OpsUpstreamTotalLatencyMsKey, OpsUpstreamAttemptCountKey,
		OpsHeadersToFirstVisibleMsKey, OpsRequestToFirstVisibleMsKey, OpsUserSlotWaitMsKey,
		OpsAccountSlotWaitMsKey, OpsResponseLatencyMsKey, OpsTimeToFirstTokenMsKey, OpsFailoverRetryWaitMsKey} {
		if opsContextValuePresent(c, key) {
			out[key] = opsContextInt64(c, key)
		}
	}
	return out
}

func IsSlowRequestDiagnostic(c *gin.Context, duration time.Duration) bool {
	for _, key := range []string{OpsRequestToFirstVisibleMsKey, OpsTimeToFirstTokenMsKey} {
		if opsContextValuePresent(c, key) {
			return opsContextInt64(c, key) >= 10_000
		}
	}
	// Missing metrics are not evidence of slow TTFT on an otherwise healthy long
	// stream. Only the instrumented bridge can prove that no output ever arrived.
	trace := opsSlowTrace(c)
	return duration >= 10*time.Second && trace != nil && trace.ClientStream &&
		trace.Upstream != nil && trace.FirstThinkingMs == nil && trace.FirstTextMs == nil && trace.FirstToolMs == nil
}

type opsSlowRequestJob struct {
	entry *OpsSlowRequestDiagnostic
	body  []byte
	bytes int64
}

type opsSlowRequestSink struct {
	repo           OpsSlowRequestRepository
	queue          chan opsSlowRequestJob
	mu             sync.RWMutex
	stopped        bool
	done           chan struct{}
	cancel         context.CancelFunc
	queuedBytes    atomic.Int64
	dropped        atomic.Uint64
	failed         atomic.Uint64
	saved          atomic.Uint64
	lastFailureLog atomic.Int64
}

func newOpsSlowRequestSink(repo OpsSlowRequestRepository) *opsSlowRequestSink {
	ctx, cancel := context.WithCancel(context.Background())
	s := &opsSlowRequestSink{repo: repo, queue: make(chan opsSlowRequestJob, 32), done: make(chan struct{}), cancel: cancel}
	go s.run(ctx)
	return s
}

func (s *opsSlowRequestSink) run(ctx context.Context) {
	defer close(s.done)
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	lastCleanup := time.Now().Add(-time.Minute)
	cleanup := func() {
		if time.Since(lastCleanup) < time.Minute {
			return
		}
		lastCleanup = time.Now()
		work, cancel := context.WithTimeout(ctx, 3*time.Second)
		err := s.repo.CleanupSlowRequestDiagnostics(work)
		cancel()
		if err != nil {
			s.recordFailure()
		}
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			cleanup()
		case job, ok := <-s.queue:
			if !ok {
				return
			}
			s.queuedBytes.Add(-job.bytes)
			job.entry.BodyGZIP, job.entry.BodyStatus = encodeSlowRequestBody(job.body, job.entry.BodyBytes)
			work, cancel := context.WithTimeout(ctx, 3*time.Second)
			err := s.repo.InsertSlowRequestDiagnostic(work, job.entry)
			cancel()
			if err != nil {
				s.recordFailure()
			} else {
				s.saved.Add(1)
			}
			cleanup()
		}
	}
}

func (s *opsSlowRequestSink) recordFailure() {
	s.failed.Add(1)
	now := time.Now().Unix()
	last := s.lastFailureLog.Load()
	if now-last >= 60 && s.lastFailureLog.CompareAndSwap(last, now) {
		log.Printf("[OpsSlowRequest] diagnostic persistence failed (total=%d); API traffic is unaffected", s.failed.Load())
	}
}

func (s *opsSlowRequestSink) enqueue(entry *OpsSlowRequestDiagnostic, body []byte) bool {
	if entry == nil || len(entry.Metadata) > 16*1024 {
		return false
	}
	if len(body) > OpsSlowRequestBodyLimit {
		body = nil
	}
	bytes := int64(len(body) + len(entry.Metadata) + 512)
	if s.queuedBytes.Add(bytes) > opsSlowQueueBytesLimit {
		s.queuedBytes.Add(-bytes)
		s.dropped.Add(1)
		return false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if !s.stopped {
		select {
		case s.queue <- opsSlowRequestJob{entry: entry, body: body, bytes: bytes}:
			return true
		default:
		}
	}
	s.queuedBytes.Add(-bytes)
	s.dropped.Add(1)
	return false
}

func (s *opsSlowRequestSink) stop() {
	if s == nil {
		return
	}
	s.mu.Lock()
	if !s.stopped {
		s.stopped = true
		close(s.queue)
	}
	s.mu.Unlock()
	select {
	case <-s.done:
	case <-time.After(4 * time.Second):
		s.cancel()
		<-s.done
	}
	s.cancel()
}

func (s *OpsService) SlowRequestCaptureEnabled(ctx context.Context) bool {
	return s != nil && s.slowRequests != nil && s.IsMonitoringEnabled(ctx)
}

// Ownership of entry and body transfers to the sink; callers must not mutate them.
func (s *OpsService) EnqueueSlowRequestDiagnostic(entry *OpsSlowRequestDiagnostic, body []byte) bool {
	if s == nil || s.slowRequests == nil {
		return false
	}
	return s.slowRequests.enqueue(entry, body)
}

func (s *OpsService) GetSlowRequestDiagnostic(ctx context.Context, id string) (*OpsSlowRequestDiagnostic, error) {
	if err := s.RequireMonitoringEnabled(ctx); err != nil {
		return nil, err
	}
	repo, ok := s.opsRepo.(OpsSlowRequestRepository)
	if !ok {
		return nil, ErrSlowRequestDiagnosticNotFound
	}
	id = strings.TrimSpace(id)
	if strings.HasPrefix(id, "client:") {
		id = strings.TrimPrefix(id, "client:")
	} else {
		id = strings.TrimPrefix(id, "local:")
	}
	if id == "" || len(id) > 128 {
		return nil, ErrSlowRequestDiagnosticNotFound
	}
	entry, err := repo.GetSlowRequestDiagnostic(ctx, id)
	if err != nil {
		return nil, err
	}
	if entry == nil || !entry.ExpiresAt.After(time.Now()) {
		return nil, ErrSlowRequestDiagnosticNotFound
	}
	if len(entry.BodyGZIP) != 0 {
		zr, err := gzip.NewReader(bytes.NewReader(entry.BodyGZIP))
		if err != nil {
			return nil, errors.New("invalid diagnostic encoding")
		}
		body, readErr := io.ReadAll(io.LimitReader(zr, OpsSlowRequestBodyLimit+1))
		_ = zr.Close()
		if readErr != nil || len(body) > OpsSlowRequestBodyLimit || !json.Valid(body) {
			return nil, errors.New("invalid diagnostic body")
		}
		entry.RequestBody = body
	}
	return entry, nil
}

var slowRequestTokenPattern = regexp.MustCompile(`(?:sk-[A-Za-z0-9_-]{16,}|Bearer\s+[A-Za-z0-9._~+/-]{16,}|eyJ[A-Za-z0-9_-]{16,}\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+)`)

// Redact credentials, not generation options such as max_tokens or tool source code.
func redactSlowRequestValue(value any, depth int) any {
	if depth > 64 {
		return "<depth limit exceeded>"
	}
	switch v := value.(type) {
	case map[string]any:
		for key, item := range v {
			normalized := strings.ToLower(strings.ReplaceAll(strings.ReplaceAll(key, "_", ""), "-", ""))
			switch normalized {
			case "authorization", "cookie", "apikey", "xapikey", "token", "accesstoken", "refreshtoken", "idtoken", "clientsecret", "password", "passwd", "privatekey", "sessionkey", "sessiontoken", "secret", "credentials":
				v[key] = "<redacted>"
			default:
				v[key] = redactSlowRequestValue(item, depth+1)
			}
		}
	case []any:
		for i := range v {
			v[i] = redactSlowRequestValue(v[i], depth+1)
		}
	case string:
		return slowRequestTokenPattern.ReplaceAllString(v, "<redacted>")
	}
	return value
}

func encodeSlowRequestBody(body []byte, originalBytes int64) ([]byte, string) {
	if originalBytes > OpsSlowRequestBodyLimit {
		return nil, "omitted_body_limit"
	}
	if len(body) == 0 || int64(len(body)) != originalBytes {
		return nil, "omitted_incomplete_body"
	}
	var value any
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	if !json.Valid(body) || decoder.Decode(&value) != nil {
		return nil, "omitted_invalid_json"
	}
	raw, err := json.Marshal(redactSlowRequestValue(value, 0))
	if err != nil || len(raw) > OpsSlowRequestBodyLimit {
		return nil, "omitted_encoding_limit"
	}
	var buf bytes.Buffer
	zw, _ := gzip.NewWriterLevel(&buf, gzip.BestSpeed)
	_, _ = zw.Write(raw)
	_ = zw.Close()
	if buf.Len() > opsSlowCompressedLimit {
		return nil, "omitted_compressed_limit"
	}
	return buf.Bytes(), "captured_credentials_redacted"
}
