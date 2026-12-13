package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestSafeUpstreamURL(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{"strips query", "https://api.anthropic.com/v1/messages?beta=true", "https://api.anthropic.com/v1/messages"},
		{"strips fragment", "https://api.openai.com/v1/responses#frag", "https://api.openai.com/v1/responses"},
		{"strips both", "https://host/path?token=secret#x", "https://host/path"},
		{"no query or fragment", "https://host/path", "https://host/path"},
		{"empty string", "", ""},
		{"whitespace only", "  ", ""},
		{"query before fragment", "https://h/p?a=1#f", "https://h/p"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, safeUpstreamURL(tt.input))
		})
	}
}

func TestSetOpsFirstVisibleLatencyUsesUpstreamHeaderTimestampOnce(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())

	MarkOpsUpstreamHeadersReceived(c)
	SetOpsFirstVisibleLatency(c)

	value, ok := c.Get(OpsHeadersToFirstVisibleMsKey)
	require.True(t, ok)
	first, ok := value.(int64)
	require.True(t, ok)
	require.GreaterOrEqual(t, first, int64(0))

	c.Set(OpsUpstreamHeadersAtKey, time.Now().Add(-time.Second))
	SetOpsFirstVisibleLatency(c)
	value, ok = c.Get(OpsHeadersToFirstVisibleMsKey)
	require.True(t, ok)
	require.Equal(t, first, value)
}

func TestSnapshotTrafficConnectionFirstVisibleClock(t *testing.T) {
	for _, tt := range []struct {
		name string
		base time.Duration
		want *int64
	}{
		{"outer logger", -15 * time.Millisecond, new(int64(65))},
		{"fractional offset", -1500 * time.Microsecond, new(int64(78))},
		{"later observation", 10 * time.Millisecond, new(int64(90))},
		{"before traffic", -time.Second, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c, _ := gin.CreateTestContext(httptest.NewRecorder())
				started := time.Now().Add(-tt.base)
				c.Set(OpsLatencyObservationStartKey, time.Now())
				require.Nil(t, SnapshotTrafficConnection(c, started).FirstVisibleMs)
				time.Sleep(80 * time.Millisecond)
				MarkOpsUpstreamHeadersReceived(c)
				RecordOpsFirstVisibleOutput(c, 12)
				time.Sleep(time.Second)
				RecordOpsFirstVisibleOutput(c, 1012)
				m := SnapshotTrafficConnection(c, started)
				require.Equal(t, tt.want, m.FirstVisibleMs)
				require.Equal(t, m.HeadersMs, m.FirstVisibleMs)
				assertOpsContextInt64(t, c, OpsRequestToFirstVisibleMsKey, 80)
				ResetOpsGatewayLatencyObservation(c)
				require.Nil(t, SnapshotTrafficConnection(c, started).FirstVisibleMs)
			})
		})
	}
}

func TestRecordOpsSlotWaitAccumulatesBySlotType(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())

	RecordOpsSlotWait(c, "user", 0)
	RecordOpsSlotWait(c, "user", 120)
	RecordOpsSlotWait(c, "account", 80)
	RecordOpsSlotWait(c, "account", 20)
	RecordOpsSlotWait(c, "unknown", 999)

	assertOpsContextInt64(t, c, OpsUserSlotWaitMsKey, 120)
	assertOpsContextInt64(t, c, OpsAccountSlotWaitMsKey, 100)
	_, exists := c.Get("unknown")
	require.False(t, exists)
}

func TestRecordOpsFirstVisibleOutputRecordsAttemptAndRequestTTFTOnce(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Set(OpsLatencyObservationStartKey, time.Now().Add(-200*time.Millisecond))
	MarkOpsUpstreamHeadersReceived(c)

	RecordOpsFirstVisibleOutput(c, 75)
	assertOpsContextInt64(t, c, OpsTimeToFirstTokenMsKey, 75)
	requestTTFT, ok := c.Get(OpsRequestToFirstVisibleMsKey)
	require.True(t, ok)
	require.GreaterOrEqual(t, requestTTFT.(int64), int64(150))

	c.Set(OpsLatencyObservationStartKey, time.Now().Add(-time.Second))
	RecordOpsFirstVisibleOutput(c, 999)
	assertOpsContextInt64(t, c, OpsTimeToFirstTokenMsKey, 75)
	assertOpsContextInt64(t, c, OpsRequestToFirstVisibleMsKey, requestTTFT.(int64))
}

func TestResetOpsGatewayLatencyObservationClearsAttemptState(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Set(OpsPreUpstreamLatencyMsKey, int64(1))
	c.Set(OpsUpstreamLatencyMsKey, int64(2))
	c.Set(OpsUpstreamHeadersAtKey, time.Now())
	c.Set(OpsHeadersToFirstVisibleMsKey, int64(3))
	c.Set(OpsRequestToFirstVisibleMsKey, int64(4))
	c.Set(OpsUserSlotWaitMsKey, int64(5))
	c.Set(OpsAccountSlotWaitMsKey, int64(6))
	c.Set(OpsLatencyObservationStartKey, time.Now())

	ResetOpsGatewayLatencyObservation(c)

	for _, key := range []string{
		OpsPreUpstreamLatencyMsKey,
		OpsUpstreamLatencyMsKey,
		OpsUpstreamHeadersAtKey,
		OpsHeadersToFirstVisibleMsKey,
		OpsRequestToFirstVisibleMsKey,
		OpsUserSlotWaitMsKey,
		OpsAccountSlotWaitMsKey,
		OpsLatencyObservationStartKey,
	} {
		value, exists := c.Get(key)
		require.True(t, exists)
		require.Nil(t, value)
	}
}

func TestLatencyObservationCanBeRecordedAfterReset(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())

	MarkOpsUpstreamHeadersReceived(c)
	SetOpsFirstVisibleLatency(c)
	ResetOpsGatewayLatencyObservation(c)
	MarkOpsUpstreamHeadersReceived(c)
	SetOpsFirstVisibleLatency(c)

	value, exists := c.Get(OpsHeadersToFirstVisibleMsKey)
	require.True(t, exists)
	latency, ok := value.(int64)
	require.True(t, ok)
	require.GreaterOrEqual(t, latency, int64(0))

	c.Set(OpsPreUpstreamLatencyMsKey, nil)
	require.False(t, opsContextValuePresent(c, OpsPreUpstreamLatencyMsKey))
	c.Set(OpsPreUpstreamLatencyMsKey, int64(1))
	require.True(t, opsContextValuePresent(c, OpsPreUpstreamLatencyMsKey))
}

func TestRecordOpsUpstreamAttemptAccumulatesAcrossRetries(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())

	RecordOpsUpstreamAttempt(c, 120, 429, false)
	RecordOpsUpstreamAttempt(c, 80, 503, false)
	RecordOpsUpstreamAttempt(c, 10, 0, true)
	RecordOpsFailoverRetryWait(c, 7000)
	RecordOpsFailoverRetryWait(c, 1000)
	RecordOpsFailoverSwitch(c)

	assertOpsContextInt64(t, c, OpsUpstreamLatencyMsKey, 10)
	assertOpsContextInt64(t, c, OpsUpstreamTotalLatencyMsKey, 210)
	assertOpsContextInt64(t, c, OpsUpstreamAttemptCountKey, 3)
	assertOpsContextInt64(t, c, OpsUpstream429CountKey, 1)
	assertOpsContextInt64(t, c, OpsUpstream5xxCountKey, 1)
	assertOpsContextInt64(t, c, OpsUpstreamTransportErrorKey, 1)
	assertOpsContextInt64(t, c, OpsFailoverRetryWaitMsKey, 8000)
	assertOpsContextInt64(t, c, OpsFailoverSwitchCountKey, 1)
}

func TestUsageRetryMetricsReachAsyncContext(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("POST", "/v1/responses", nil)
	BeginOpsGatewayLatencyObservation(c)
	RecordOpsUpstreamAttempt(c, 120, 503, false)
	RecordOpsFailoverRetryWait(c, 700)
	RecordOpsFailoverSwitch(c)
	RecordOpsUpstreamAttempt(c, 30, 200, false)
	queued := PropagateUsageRequestMetrics(c.Request.Context(), context.Background())
	require.Equal(t, UsageRequestMetrics{RetryCount: 1, RetryDurationMs: 820}, UsageRequestMetricsFromContext(queued))

	// A queued bill must retain its snapshot when another turn starts.
	RecordOpsUpstreamAttempt(c, 40, 200, false)
	SnapshotUsageRequestMetrics(c)
	require.Equal(t, UsageRequestMetrics{RetryCount: 1, RetryDurationMs: 820}, UsageRequestMetricsFromContext(queued))
}

func TestUsageRetryMetricsCountOnlyDispatchedAttempts(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	BeginOpsGatewayLatencyObservation(c)
	proxyID := int64(7)
	s := &OpenAIGatewayService{} // A missing proxy binding fails before a transport is needed.
	_, err := s.doOpenAIUpstream(c.Request, "", &Account{Platform: PlatformOpenAI, ProxyID: &proxyID}, c)
	require.ErrorContains(t, err, "proxy")
	RecordOpsFailoverSwitch(c)
	RecordOpsFailoverRetryWait(c, 500)
	calls := 0
	for _, status := range []int{http.StatusTooManyRequests, http.StatusServiceUnavailable, http.StatusOK} {
		_, err := observeGatewayUpstream(c, func() (*http.Response, error) {
			calls++
			return &http.Response{StatusCode: status}, nil
		})
		require.NoError(t, err)
		queued := PropagateUsageRequestMetrics(c.Request.Context(), context.Background())
		metrics := UsageRequestMetricsFromContext(queued)
		require.Equal(t, calls-1, metrics.RetryCount)
		require.EqualValues(t, calls, *SnapshotTrafficConnection(c, time.Time{}).Attempts)
		if calls == 1 {
			require.Zero(t, metrics.RetryDurationMs)
		}
	}
}

func TestUsageRetryMetricsWaitAloneIsNotARetry(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	BeginOpsGatewayLatencyObservation(c)
	RecordOpsUpstreamAttempt(c, 80, 429, false)
	RecordOpsFailoverRetryWait(c, 500)
	require.Equal(t, UsageRequestMetrics{}, UsageRequestMetricsFromContext(c.Request.Context()))
	assertOpsContextInt64(t, c, OpsFailoverRetryWaitMsKey, 500)
	RecordOpsUpstreamAttempt(c, 35, 200, false)
	require.Equal(t, UsageRequestMetrics{RetryCount: 1, RetryDurationMs: 580}, UsageRequestMetricsFromContext(c.Request.Context()))
}

func TestUsageRetryTraceStaysBoundedAndTurnScoped(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	BeginOpsGatewayLatencyObservation(c)
	RecordOpsUpstreamAttempt(c, 25, 429, false)
	require.Empty(t, SnapshotTrafficConnection(c, time.Time{}).RetryAttempts)
	RecordOpsUpstreamAttempt(c, 40, 0, true)
	RecordOpsUpstreamAttempt(c, 90, 200, false)
	trace := SnapshotTrafficConnection(c, time.Time{})
	want := []UsageAttempt{
		{Discarded: true, Status: 429, ElapsedMs: 25},
		{Discarded: true, ElapsedMs: 40},
		{Status: 200, ElapsedMs: 90},
	}
	require.Equal(t, want, trace.RetryAttempts)
	require.Equal(t, new(65), trace.RetryDurationMs)
	for range maxUsageAttemptDetails {
		RecordOpsUpstreamAttempt(c, 1, 503, false)
	}
	require.Len(t, SnapshotTrafficConnection(c, time.Time{}).RetryAttempts, maxUsageAttemptDetails)
	require.Equal(t, maxUsageAttemptDetails+2, SnapshotUsageRequestMetrics(c).RetryCount)
	BeginOpsStreamTurn(c, 2)
	RecordOpsUpstreamAttempt(c, 10, 200, false)
	require.Empty(t, SnapshotTrafficConnection(c, time.Time{}).RetryAttempts)
	require.Zero(t, SnapshotUsageRequestMetrics(c).RetryCount)
	require.Equal(t, want, trace.RetryAttempts, "later attempts must not mutate the captured trace")
}

func TestUsageRetryMetricsZeroTurnDoesNotInheritPreviousTurn(t *testing.T) {
	parent := WithUsageRequestMetrics(context.Background(), UsageRequestMetrics{RetryCount: 2, RetryDurationMs: 5000})
	nextTurn := WithUsageRequestMetrics(parent, UsageRequestMetrics{})
	queued := PropagateUsageRequestMetrics(nextTurn, context.Background())
	require.Equal(t, UsageRequestMetrics{}, UsageRequestMetricsFromContext(queued))
}

func TestBeginOpsGatewayLatencyObservationPreservesFailoverTotals(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())

	BeginOpsGatewayLatencyObservation(c)
	RecordOpsUpstreamAttempt(c, 25, 429, false)
	BeginOpsGatewayLatencyObservation(c)

	assertOpsContextInt64(t, c, OpsUpstreamTotalLatencyMsKey, 25)
	assertOpsContextInt64(t, c, OpsUpstreamAttemptCountKey, 1)

	ResetOpsGatewayLatencyObservation(c)
	value, exists := c.Get(OpsUpstreamTotalLatencyMsKey)
	require.True(t, exists)
	require.Nil(t, value)
}

func assertOpsContextInt64(t *testing.T, c *gin.Context, key string, want int64) {
	t.Helper()
	value, exists := c.Get(key)
	require.True(t, exists, "missing context key %s", key)
	got, ok := value.(int64)
	require.True(t, ok, "context key %s has type %T", key, value)
	require.Equal(t, want, got, "context key %s", key)
}

func TestOpsUpstreamErrorEventKeepsExplicitProxySnapshotPerAttempt(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())

	oldProxyID := int64(10060)
	oldProxy := &Proxy{
		ID:       oldProxyID,
		Name:     "wldsg82-ipv6-10060",
		Protocol: "socks5",
		Host:     "old-proxy.example",
		Username: "proxy-user",
		Password: "proxy-secret",
	}
	oldAccount := &Account{
		ID:       11,
		Name:     "old-account",
		Platform: PlatformOpenAI,
		ProxyID:  &oldProxyID,
		Proxy:    oldProxy,
	}
	appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
		AccountID: oldAccount.ID,
		ProxyID:   opsUpstreamProxyID(oldAccount),
		ProxyName: opsUpstreamProxyName(oldAccount),
		Kind:      "retry",
	})

	newProxyID := int64(8001)
	newAccount := &Account{
		ID:       12,
		Name:     "new-account",
		Platform: PlatformOpenAI,
		ProxyID:  &newProxyID,
		Proxy:    &Proxy{ID: newProxyID, Name: "oxylabs-uk-8001"},
	}
	appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
		AccountID: newAccount.ID,
		ProxyID:   opsUpstreamProxyID(newAccount),
		ProxyName: opsUpstreamProxyName(newAccount),
		Kind:      "failover",
	})

	// Mutating the selected account after both attempts must not rewrite history.
	oldProxy.Name = "mutated-current-proxy"
	oldAccount.ProxyID = &newProxyID
	oldAccount.Proxy = newAccount.Proxy

	raw, ok := c.Get(OpsUpstreamErrorsKey)
	require.True(t, ok)
	events, ok := raw.([]*OpsUpstreamErrorEvent)
	require.True(t, ok)
	require.Len(t, events, 2)

	require.Equal(t, int64(10060), *events[0].ProxyID)
	require.Equal(t, "wldsg82-ipv6-10060", events[0].ProxyName)

	require.Equal(t, int64(8001), *events[1].ProxyID)
	require.Equal(t, "oxylabs-uk-8001", events[1].ProxyName)

	encoded := marshalOpsUpstreamErrors(events)
	require.NotNil(t, encoded)
	require.NotContains(t, *encoded, "old-proxy.example")
	require.NotContains(t, *encoded, "proxy-user")
	require.NotContains(t, *encoded, "proxy-secret")
}

func TestOpsUpstreamProxyFieldAccessors(t *testing.T) {
	gin.SetMode(gin.TestMode)

	boundID := int64(7)
	backupID := int64(8)
	tests := []struct {
		name     string
		account  *Account
		wantID   *int64
		wantName string
	}{
		{
			name:     "actual proxy object is authoritative",
			account:  &Account{ProxyID: &boundID, Proxy: &Proxy{ID: backupID, Name: "backup-uk"}},
			wantID:   &backupID,
			wantName: "backup-uk",
		},
		{
			name:     "proxy object without binding id is not a configured route",
			account:  &Account{Proxy: &Proxy{ID: backupID, Name: "hydrated-proxy"}},
			wantName: opsProxyNameDirect,
		},
		{
			name:     "hydrated proxy without durable id is unknown, never id=null plus a real name",
			account:  &Account{ProxyID: &boundID, Proxy: &Proxy{Name: "transient-proxy"}},
			wantName: opsProxyNameUnknown,
		},
		{
			name:     "blank proxy name gets the unnamed placeholder",
			account:  &Account{ProxyID: &boundID, Proxy: &Proxy{ID: boundID, Name: "   "}},
			wantID:   &boundID,
			wantName: opsProxyNameUnnamed,
		},
		{
			name:     "account has no proxy",
			account:  &Account{},
			wantName: opsProxyNameDirect,
		},
		{
			name:     "configured proxy was not hydrated and transport is direct",
			account:  &Account{ProxyID: &backupID},
			wantName: opsProxyNameDirect,
		},
		{
			name:     "missing attempt account",
			account:  nil,
			wantName: opsProxyNameUnknown,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
				ProxyID:   opsUpstreamProxyID(tt.account),
				ProxyName: opsUpstreamProxyName(tt.account),
				Kind:      "request_error",
			})
			raw, ok := c.Get(OpsUpstreamErrorsKey)
			require.True(t, ok)
			events, ok := raw.([]*OpsUpstreamErrorEvent)
			require.True(t, ok)
			require.Len(t, events, 1)
			event := events[0]
			if tt.wantID == nil {
				require.Nil(t, event.ProxyID)
			} else {
				require.NotNil(t, event.ProxyID)
				require.Equal(t, *tt.wantID, *event.ProxyID)
			}
			require.Equal(t, tt.wantName, event.ProxyName)
		})
	}
}

func TestOpsUpstreamErrorEventRetryKeepsExplicitAttemptProxy(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	proxyID := int64(10060)
	account := &Account{ProxyID: &proxyID, Proxy: &Proxy{ID: proxyID, Name: "retry-proxy"}}

	appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
		ProxyID:   opsUpstreamProxyID(account),
		ProxyName: opsUpstreamProxyName(account),
		Kind:      "retry",
	})
	appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
		ProxyID:   opsUpstreamProxyID(account),
		ProxyName: opsUpstreamProxyName(account),
		Kind:      "retry_exhausted",
	})

	raw, ok := c.Get(OpsUpstreamErrorsKey)
	require.True(t, ok)
	events, ok := raw.([]*OpsUpstreamErrorEvent)
	require.True(t, ok)
	require.Len(t, events, 2)
	for _, event := range events {
		require.NotNil(t, event.ProxyID)
		require.Equal(t, proxyID, *event.ProxyID)
		require.Equal(t, "retry-proxy", event.ProxyName)
	}
}

func TestNormalizeOpsUpstreamProxyAttributionEnforcesSentinelInvariant(t *testing.T) {
	positive := int64(7)
	zero := int64(0)
	tests := []struct {
		name     string
		in       OpsUpstreamErrorEvent
		wantID   *int64
		wantName string
	}{
		{name: "id with name kept", in: OpsUpstreamErrorEvent{ProxyID: &positive, ProxyName: "eu-1"}, wantID: &positive, wantName: "eu-1"},
		{name: "id without name gets placeholder", in: OpsUpstreamErrorEvent{ProxyID: &positive}, wantID: &positive, wantName: opsProxyNameUnnamed},
		{name: "null id with real name collapses to unknown", in: OpsUpstreamErrorEvent{ProxyName: "eu-1"}, wantName: opsProxyNameUnknown},
		{name: "zero id with real name collapses to unknown", in: OpsUpstreamErrorEvent{ProxyID: &zero, ProxyName: "eu-1"}, wantName: opsProxyNameUnknown},
		{name: "explicit direct preserved", in: OpsUpstreamErrorEvent{ProxyName: opsProxyNameDirect}, wantName: opsProxyNameDirect},
		{name: "empty is unknown", in: OpsUpstreamErrorEvent{}, wantName: opsProxyNameUnknown},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ev := tt.in
			normalizeOpsUpstreamProxyAttribution(&ev)
			if tt.wantID == nil {
				require.Nil(t, ev.ProxyID)
			} else {
				require.NotNil(t, ev.ProxyID)
				require.Equal(t, *tt.wantID, *ev.ProxyID)
			}
			require.Equal(t, tt.wantName, ev.ProxyName)
		})
	}
}

func TestNormalizeOpsUpstreamErrorsJSONPreservesUnknownKeysAndOrder(t *testing.T) {
	// A legacy row written by an older struct version: it carries a key the
	// current struct no longer has, and mixes explicit/legacy attribution.
	raw := `[` +
		`{"at_unix_ms":1,"account_id":42,"upstream_request_body":"legacy-only-key","kind":"http_error"},` +
		`{"at_unix_ms":2,"proxy_id":null,"proxy_name":"direct/no_proxy","kind":"request_error"},` +
		`{"at_unix_ms":3,"proxy_id":9,"proxy_name":"eu-9","kind":"failover"},` +
		`{"at_unix_ms":4,"proxy_id":0,"proxy_name":"stale-name","kind":"retry"},` +
		`{"at_unix_ms":5,"proxy_id":11,"proxy_name":"","kind":"retry"}` +
		`]`

	out, err := normalizeOpsUpstreamErrorsJSON(raw)
	require.NoError(t, err)

	// Legacy-only key and original key order survive.
	require.Contains(t, out, `"upstream_request_body":"legacy-only-key"`)
	require.True(t, strings.Index(out, `"at_unix_ms":1`) < strings.Index(out, `"account_id":42`))

	events, err := ParseOpsUpstreamErrors(out)
	require.NoError(t, err)
	require.Len(t, events, 5)
	require.Nil(t, events[0].ProxyID)
	require.Equal(t, opsProxyNameUnknown, events[0].ProxyName)
	require.Nil(t, events[1].ProxyID)
	require.Equal(t, opsProxyNameDirect, events[1].ProxyName)
	require.NotNil(t, events[2].ProxyID)
	require.Equal(t, int64(9), *events[2].ProxyID)
	require.Equal(t, "eu-9", events[2].ProxyName)
	require.Nil(t, events[3].ProxyID)
	require.Equal(t, opsProxyNameUnknown, events[3].ProxyName)
	require.NotNil(t, events[4].ProxyID)
	require.Equal(t, opsProxyNameUnnamed, events[4].ProxyName)

	// Already-normalized input is returned byte-for-byte.
	again, err := normalizeOpsUpstreamErrorsJSON(out)
	require.NoError(t, err)
	require.Equal(t, out, again)

	_, err = normalizeOpsUpstreamErrorsJSON(`{"not":"an array"}`)
	require.Error(t, err)
	_, err = normalizeOpsUpstreamErrorsJSON(`[not json`)
	require.Error(t, err)
}

func TestParseOpsUpstreamErrorsMarksLegacyProxyAttributionUnknown(t *testing.T) {
	events, err := ParseOpsUpstreamErrors(`[{"account_id":42,"account_name":"legacy","kind":"http_error"}]`)
	require.NoError(t, err)
	require.Len(t, events, 1)
	require.Nil(t, events[0].ProxyID)
	require.Equal(t, opsProxyNameUnknown, events[0].ProxyName)
}

func TestParseOpsUpstreamErrorsPreservesExplicitDirectAttribution(t *testing.T) {
	events, err := ParseOpsUpstreamErrors(`[{"proxy_id":null,"proxy_name":"direct/no_proxy","kind":"request_error"}]`)
	require.NoError(t, err)
	require.Len(t, events, 1)
	require.Nil(t, events[0].ProxyID)
	require.Equal(t, opsProxyNameDirect, events[0].ProxyName)
}

func TestOpsServiceGetErrorLogByIDNormalizesLegacyProxyAttribution(t *testing.T) {
	repo := &opsRepoMock{
		GetErrorLogByIDFn: func(context.Context, int64) (*OpsErrorLogDetail, error) {
			return &OpsErrorLogDetail{UpstreamErrors: `[{"account_id":42,"kind":"http_error"}]`}, nil
		},
	}
	svc := NewOpsService(repo, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)

	detail, err := svc.GetErrorLogByID(context.Background(), 1)
	require.NoError(t, err)
	require.NotNil(t, detail)
	require.Contains(t, detail.UpstreamErrors, `"proxy_name":"unknown"`)
	require.Contains(t, detail.UpstreamErrors, `"proxy_id":null`)
	require.NotContains(t, detail.UpstreamErrors, `"proxy_mode"`)
	require.NotContains(t, detail.UpstreamErrors, `"proxy_source"`)
	require.NotContains(t, detail.UpstreamErrors, `"proxy_fallback"`)
}
