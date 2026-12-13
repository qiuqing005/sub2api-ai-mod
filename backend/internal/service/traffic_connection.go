package service

import (
	"context"
	"errors"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/gin-gonic/gin"
)

var ErrTrafficConnectionMissing = infraerrors.NotFound("TRAFFIC_CONNECTION_MISSING", "No completed connection observation found")
var ErrTrafficConnectionAmbiguous = infraerrors.Conflict("TRAFFIC_CONNECTION_AMBIGUOUS", "Multiple observations share this request ID; select a traffic event")

type UsageAttempt struct {
	StartedAtMs     int64 `json:"started_at_ms,omitempty"`
	Discarded       bool  `json:"discarded,omitempty"`
	Status          int   `json:"status"`
	ElapsedMs       int64 `json:"elapsed_ms"`
	StreamStatus    int   `json:"stream_status,omitempty"`
	StreamFailureMs int64 `json:"stream_failure_ms,omitempty"`
}

// Only numeric, observed fields cross the worker boundary. Never persist
// upstream messages, URLs, header values, request bodies or response bodies.
type TrafficConnectionMetrics struct {
	BodyReadMs      *int64         `json:"body_read_ms,omitempty"`
	FirstAttemptMs  *int64         `json:"first_attempt_ms,omitempty"`
	HeadersMs       *int64         `json:"headers_ms,omitempty"`
	FirstVisibleMs  *int64         `json:"first_visible_ms,omitempty"`
	UserWaitMs      *int64         `json:"user_wait_ms,omitempty"`
	AccountWaitMs   *int64         `json:"account_wait_ms,omitempty"`
	RetryWaitMs     *int64         `json:"retry_wait_ms,omitempty"`
	UpstreamTotalMs *int64         `json:"upstream_total_ms,omitempty"`
	Attempts        *int64         `json:"attempts,omitempty"`
	RetryAttempts   []UsageAttempt `json:"retry_attempts,omitempty"`
	RetryDurationMs *int           `json:"retry_duration_ms,omitempty"`
	TransportErrors *int64         `json:"transport_errors,omitempty"`
	UpstreamStatus  *int64         `json:"upstream_status,omitempty"`
}

const opsLastAttemptStatusKey = "ops_last_attempt_http_status"
const opsRetryAttemptsKey = "ops_retry_attempts"
const opsFirstStreamFailureKey = "ops_first_stream_failure"
const maxUsageAttemptDetails = 32

func usageAttemptTime(c *gin.Context, key string) int64 {
	v, _ := c.Get(key)
	if t, ok := v.(time.Time); ok && !t.IsZero() {
		return t.UnixMilli()
	}
	return 0
}

// Headers are already recorded when an HTTP 200 stream fails. Preserve
// their status and latency separately from the subsequent failure.
func recordUsageStreamFailure(c *gin.Context, status int) {
	n := opsContextInt64(c, OpsUpstreamAttemptCountKey)
	httpStatus := opsContextInt64(c, opsLastAttemptStatusKey)
	if n < 1 || n > maxUsageAttemptDetails || httpStatus < 200 || httpStatus >= 300 || status < 400 {
		return
	}
	attempt := UsageAttempt{Status: int(httpStatus), ElapsedMs: opsContextInt64(c, OpsUpstreamLatencyMsKey), StreamStatus: status}
	attempt.StartedAtMs = usageAttemptTime(c, OpsUpstreamLastAttemptAtKey)
	attempt.StreamFailureMs = attempt.ElapsedMs
	if v, ok := c.Get(OpsUpstreamLastAttemptAtKey); ok {
		if start, ok := v.(time.Time); ok && !start.IsZero() {
			if elapsed := time.Since(start).Milliseconds(); elapsed > attempt.ElapsedMs {
				attempt.StreamFailureMs = elapsed
			}
		}
	}
	if n == 1 {
		c.Set(opsFirstStreamFailureKey, attempt)
		return
	}
	raw, _ := c.Get(opsRetryAttemptsKey)
	if chain, ok := raw.([]UsageAttempt); ok && int64(len(chain)) == n {
		// Do not mutate a trace already copied to an async worker.
		updated := append([]UsageAttempt(nil), chain...)
		updated[n-1] = attempt
		c.Set(opsRetryAttemptsKey, updated)
	}
}

// Only allocate a trace once a second dispatch actually returns. Keep the full
// count even for exceptionally long chains; no request or account data is stored.
func recordUsageAttempt(c *gin.Context, status int, elapsedMs int64) {
	n := opsContextInt64(c, OpsUpstreamAttemptCountKey)
	if n < 1 || n > maxUsageAttemptDetails {
		return
	}
	raw, _ := c.Get(opsRetryAttemptsKey)
	chain, _ := raw.([]UsageAttempt)
	if n == 1 {
		raw, _ := c.Get(opsFirstStreamFailureKey)
		first, ok := raw.(UsageAttempt)
		if !ok {
			first = UsageAttempt{
				Status:    int(opsContextInt64(c, opsLastAttemptStatusKey)),
				ElapsedMs: opsContextInt64(c, OpsUpstreamLatencyMsKey),
			}
		}
		first.StartedAtMs = usageAttemptTime(c, OpsUpstreamFirstAttemptAtKey)
		chain = append(chain, first)
	}
	if len(chain) > 0 {
		chain = append([]UsageAttempt(nil), chain...)
		chain[len(chain)-1].Discarded = true
	}
	if n < maxUsageAttemptDetails {
		chain = append(chain, UsageAttempt{Status: status, ElapsedMs: elapsedMs, StartedAtMs: usageAttemptTime(c, OpsUpstreamLastAttemptAtKey)})
	}
	c.Set(opsRetryAttemptsKey, chain)
}

func SnapshotTrafficConnection(c *gin.Context, started time.Time) *TrafficConnectionMetrics {
	number := func(key string) *int64 {
		if !opsContextValuePresent(c, key) {
			return nil
		}
		n := opsContextInt64(c, key)
		return &n
	}
	offset := func(key string) *int64 {
		v, _ := c.Get(key)
		t, ok := v.(time.Time)
		if !ok || t.Before(started) {
			return nil
		}
		ms := t.Sub(started).Milliseconds()
		return &ms
	}
	m := &TrafficConnectionMetrics{FirstAttemptMs: offset(OpsUpstreamFirstAttemptAtKey), HeadersMs: offset(OpsUpstreamHeadersAtKey),
		BodyReadMs: httputil.RequestBodyReadMillis(c.Request),
		UserWaitMs: number(OpsUserSlotWaitMsKey), AccountWaitMs: number(OpsAccountSlotWaitMsKey), RetryWaitMs: number(OpsFailoverRetryWaitMsKey),
		UpstreamTotalMs: number(OpsUpstreamTotalLatencyMsKey), Attempts: number(OpsUpstreamAttemptCountKey),
		TransportErrors: number(OpsUpstreamTransportErrorKey), UpstreamStatus: number(opsLastAttemptStatusKey)}
	if m.UpstreamStatus != nil && *m.UpstreamStatus == 0 {
		m.UpstreamStatus = nil
	}
	if m.Attempts != nil && *m.Attempts > 1 {
		raw, _ := c.Get(opsRetryAttemptsKey)
		m.RetryAttempts, _ = raw.([]UsageAttempt)
		metrics := usageMetricsFromAttempts(c)
		m.RetryDurationMs = &metrics.RetryDurationMs
	}
	// Logger starts before UserTraffic. Offset the event itself, not the
	// logger's start or an already rounded request duration.
	m.FirstVisibleMs = offset(opsFirstVisibleAtKey)
	return m
}

func (s *UsageService) TrafficConnection(ctx context.Context, requestID, eventID string, errorID int64) (*TrafficEvent, error) {
	r, ok := s.usageRepo.(interface {
		TrafficConnection(context.Context, string, string, int64) (*TrafficEvent, error)
	})
	if !ok {
		return nil, errors.New("traffic connection repository unavailable")
	}
	return r.TrafficConnection(ctx, requestID, eventID, errorID)
}
