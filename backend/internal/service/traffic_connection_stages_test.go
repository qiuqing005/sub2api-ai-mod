package service

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type usageLocalUpstream struct {
	HTTPUpstream
	client *http.Client
}

func (u usageLocalUpstream) Do(r *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	return u.client.Do(r)
}

func TestUsageInspectionLocalTLSAndReuse(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		time.Sleep(5 * time.Millisecond)
		_, _ = io.WriteString(w, "ok")
	}))
	defer srv.Close()
	start := time.Now()
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader("private-input"))
	_, err := httputil.ReadRequestBodyWithPrealloc(c.Request)
	require.NoError(t, err)
	_, err = httputil.ReadRequestBodyWithPrealloc(c.Request)
	require.NoError(t, err)
	BeginUsageStage(c, "parse")()
	up := observeHTTPUpstream(c, usageLocalUpstream{client: srv.Client()})
	for range 2 {
		r, err := http.NewRequestWithContext(t.Context(), "POST", srv.URL, strings.NewReader("private-body"))
		require.NoError(t, err)
		resp, err := up.Do(r, "", 1, 1)
		require.NoError(t, err)
		_, err = io.Copy(io.Discard, resp.Body)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
	}
	m := SnapshotTrafficConnection(c, start)
	require.Nil(t, m.FirstVisibleMs, "reading upstream headers and body is not a client-visible output")
	counts := map[string]int{}
	for _, stage := range m.Stages {
		require.GreaterOrEqual(t, stage.EndMs, stage.StartMs)
		counts[stage.Kind]++
		switch stage.Kind {
		case "connect":
			require.Equal(t, stage.Attempt == 2, stage.Reused)
		case "wait":
			require.GreaterOrEqual(t, stage.EndMs-stage.StartMs, int64(3))
		}
	}
	require.Equal(t, map[string]int{"receive": 1, "parse": 1, "connect": 2, "tcp": 1, "tls": 1, "wait": 2}, counts)
	require.NotNil(t, m.Transport)
	require.EqualValues(t, len("private-body"), *m.Transport.WireBytes)
	raw, err := json.Marshal(m)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "private")
	BeginOpsStreamTurn(c, 2)
	next := SnapshotTrafficConnection(c, time.Now())
	require.Nil(t, next.Transport)
	require.Empty(t, next.Stages)
}

func TestUsageInspectionAttemptAccountsAndVisibleClock(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("POST", "/", nil)
	start := time.Now()
	send := func(account int64, offset time.Duration, code int) {
		c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), ctxkey.AccountID, account))
		c.Set(OpsUpstreamLastAttemptAtKey, start.Add(offset))
		RecordOpsUpstreamAttempt(c, 10, code, false)
	}
	c.Set(OpsUpstreamFirstAttemptAtKey, start)
	RecordUsageTransport(c, UsageTransportObservation{Encoding: "gzip"})
	send(31, 0, 200)
	RecordOpsUpstreamSemanticStatus(c, 503)
	single := SnapshotTrafficConnection(c, start)
	require.NotNil(t, single.SingleAttempt)
	require.NotNil(t, single.Transport)
	require.Equal(t, "gzip", single.Transport.Encoding)
	require.Equal(t, 503, single.SingleAttempt.StreamStatus)
	require.Nil(t, single.LastFirstMs)
	send(31, time.Second, 429)
	send(42, 2*time.Second, 200)
	c.Set(opsFirstVisibleAtKey, start.Add(2050*time.Millisecond))
	m := SnapshotTrafficConnection(c, start)
	require.Nil(t, m.Transport, "unobserved final payload must not inherit first attempt encoding")
	require.Equal(t, map[int64]int64{1: 31, 2: 31, 3: 42}, m.AttemptAccounts)
	require.Len(t, single.AttemptAccounts, 1)
	require.EqualValues(t, 50, *m.LastFirstMs)
	require.EqualValues(t, 2050, *m.FirstVisibleMs)
	require.EqualValues(t, 2000, *m.RetryDurationMs)
	raw, err := json.Marshal(m.RetryAttempts)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "account")
	ResetOpsGatewayLatencyObservation(c)
	send(0, 3*time.Second, 200)
	require.Empty(t, SnapshotTrafficConnection(c, start).AttemptAccounts)
}

func TestUsageInspectionClockAndDrainSurviveWorkerHandoff(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("POST", "/v1/responses", nil)
	BeginOpsGatewayLatencyObservation(c)
	start := time.Now().Add(-2 * time.Second)
	c.Set(OpsUpstreamLastAttemptAtKey, time.Now().Add(-15*time.Millisecond))
	RecordOpsUpstreamAttempt(c, 1, 200, false)
	RecordOpsFirstVisibleOutput(c, 15)
	traffic := SnapshotTrafficConnection(c, start)
	parent, cancel := context.WithCancel(c.Request.Context())
	ctx, drain := WithNonStreamDisconnectDrain(parent, time.Second)
	defer drain.Stop()
	cancel()
	require.True(t, drain.Begin())
	require.True(t, drain.MarkBilling())
	queued := PropagateUsageRequestMetrics(ctx, context.Background())
	require.Nil(t, NonStreamDisconnectDrainFromContext(queued))
	first := UsageRequestMetricsFromContext(queued)
	require.True(t, first.DrainSettlement)
	require.NotNil(t, traffic.FirstVisibleMs)
	require.GreaterOrEqual(t, *traffic.FirstVisibleMs, int64(2000))
	require.NotNil(t, traffic.LastFirstMs)
	require.Less(t, *traffic.LastFirstMs, *traffic.FirstVisibleMs)
	worker := PropagateUsageRequestMetrics(queued, context.Background())
	require.Equal(t, first, UsageRequestMetricsFromContext(worker))
}

func TestUsageInspectionDoesNotOverrideForwardTiming(t *testing.T) {
	repo := &openAIRecordUsageLogRepoStub{inserted: true}
	svc := newOpenAIRecordUsageServiceForTest(repo, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, nil)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("POST", "/v1/responses", nil)
	BeginOpsGatewayLatencyObservation(c)
	start := time.Now().Add(-12 * time.Second)
	c.Set(OpsLatencyObservationStartKey, start)
	c.Set(OpsUpstreamLastAttemptAtKey, time.Now().Add(-800*time.Millisecond))
	RecordOpsUpstreamAttempt(c, 100, 200, false)
	RecordOpsFirstVisibleOutput(c, 800)
	require.GreaterOrEqual(t, *SnapshotTrafficConnection(c, start).FirstVisibleMs, int64(12000))
	ctx := PropagateUsageRequestMetrics(c.Request.Context(), context.Background())
	semanticMs := 300
	err := svc.RecordUsage(ctx, &OpenAIRecordUsageInput{
		Result: &OpenAIForwardResult{
			RequestID: "separate_clocks", Model: "gpt-5.1", Stream: true,
			FirstTokenMs: &semanticMs, Duration: 2 * time.Second,
			Usage: OpenAIUsage{InputTokens: 20, OutputTokens: 10},
		},
		APIKey: &APIKey{ID: 10, GroupID: i64p(11), Group: &Group{ID: 11, RateMultiplier: 1}},
		User:   &User{ID: 20}, Account: &Account{ID: 30},
	})
	require.NoError(t, err)
	require.NotNil(t, repo.lastLog)
	require.Equal(t, 300, *repo.lastLog.FirstTokenMs)
	require.Equal(t, 2000, *repo.lastLog.DurationMs)
}

type ambiguousUsageReceipt struct{ UsageLogRepository }

func (ambiguousUsageReceipt) UsageConnection(context.Context, int64) (*TrafficEvent, error) {
	return nil, ErrTrafficConnectionAmbiguous
}

func (ambiguousUsageReceipt) UsageInspectionSettlement(context.Context, int64) (*UsageInspectionSettlement, error) {
	return &UsageInspectionSettlement{Status: "partial"}, nil
}

func TestUsageInspectionAmbiguityPreservesExactReceipt(t *testing.T) {
	s := NewUsageService(ambiguousUsageReceipt{}, nil, nil, nil)
	result, err := s.UsageConnection(t.Context(), 3)
	require.NoError(t, err)
	require.Nil(t, result.TrafficEvent)
	require.Equal(t, "partial", result.Settlement.Status)
}

func TestUsageInspectionTraceBoundariesAndPrivacy(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("POST", "/", nil)
	start := time.Now()
	o := &inflightObserver{snap: UsageInflightSnapshot{StartedAt: start}}
	c.Set(UsageInflightRequestContextKey, o)
	done := BeginUsageStage(c, "queue")
	require.Equal(t, "queue", o.snap.Stage)
	require.NotNil(t, o.snap.StageStartedAt)
	done()
	req := TraceUsageConnection(c, httptest.NewRequest("POST", "/private", nil))
	trace := httptrace.ContextClientTrace(req.Context())
	require.NotNil(t, trace)
	trace.GetConn("private")
	require.Equal(t, "connect", o.snap.Stage)
	trace.GotConn(httptrace.GotConnInfo{Reused: true})
	trace.WroteRequest(httptrace.WroteRequestInfo{})
	require.Equal(t, "wait", o.snap.Stage)
	trace.GotFirstResponseByte()
	require.Nil(t, o.snap.FirstTokenMs)
	recordInflightVisible(c)
	require.Equal(t, "output", o.snap.Stage)
	o.markDisconnected(time.Now())
	trace.WroteRequest(httptrace.WroteRequestInfo{})
	require.Equal(t, "drain", o.snap.Stage)
	RecordUsageTransport(c, UsageTransportObservation{Encoding: "private"})
	RecordOpsUpstreamAttempt(c, 0, 200, false)
	m := SnapshotTrafficConnection(c, start)
	require.NotNil(t, m.Transport)
	require.Empty(t, m.Transport.Encoding)
	require.Len(t, m.Stages, 3)
	require.Equal(t, "connect", m.Stages[1].Kind)
	require.True(t, m.Stages[1].Reused)
	require.Equal(t, "wait", m.Stages[2].Kind)
	require.Nil(t, m.FirstVisibleMs)
	raw, err := json.Marshal(m)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "private")
}

func TestUsageInspectionDrainOutcomeReadOnly(t *testing.T) {
	for state, outcome := range map[nonStreamDrainState]string{
		drainCompleted: "submitted", drainTimedOut: "timed_out", drainRejected: "rejected",
		drainUnbilled: "unbilled", drainPending: "", drainStopped: "not_triggered",
	} {
		d := &NonStreamDisconnectDrain{state: state}
		require.Equal(t, outcome, usageDrainOutcome(d))
		require.Equal(t, state, d.state)
	}
	require.Empty(t, usageDrainOutcome(nil))
}
