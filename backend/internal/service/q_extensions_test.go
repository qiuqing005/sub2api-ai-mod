//go:build unit

package service

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestQExtensionKeyScope(t *testing.T) {
	key := profitAuthTestAPIKey()
	key.RoutePolicy = KeyRoutePolicy{AccountIDs: []int64{5}, MaxInputTokens: 40}
	s := &APIKeyService{}
	raw, err := json.Marshal(s.snapshotFromAPIKey(context.Background(), key))
	require.NoError(t, err)
	var saved APIKeyAuthSnapshot
	require.NoError(t, json.Unmarshal(raw, &saved))
	p := s.snapshotToAPIKey("", &saved).RoutePolicy
	require.Equal(t, key.RoutePolicy, p)
	ctx := WithKeyPolicy(context.Background(), p)
	base := []Account{{ID: 4}, {ID: 5}}
	result := keyAccountCandidates(ctx, base)
	require.Len(t, result, 1)
	require.Equal(t, int64(5), result[0].ID)
	require.Equal(t, int64(4), base[0].ID)
	require.Empty(t, keyAccountCandidates(ctx, base[:1]))
	released := false
	_, err = (&OpenAIGatewayService{}).newSelectionResult(ctx, nil, &base[0], true, func() { released = true }, nil)
	require.ErrorIs(t, err, ErrNoAvailableAccounts)
	require.True(t, released)
	require.NoError(t, p.CheckInput([]byte(`{"model":"gpt-5","input":"short"}`)))
	for _, field := range []string{"input", "messages", "contents", "tools", "instructions", "system"} {
		body, _ := json.Marshal(map[string]any{"model": "gpt-5", field: []string{strings.Repeat("sample text ", 150)}})
		require.ErrorContains(t, p.CheckInput(body), "context limit")
		require.NoError(t, (KeyRoutePolicy{}).CheckInput(body))
	}
}

func TestQExtensionAttemptTiming(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("POST", "/", nil)
	first := beginGatewayUpstreamAttempt(c)
	RecordOpsUpstreamAttempt(c, 15, 200, false)
	recordUsageStreamFailure(c, 503)
	second := beginGatewayUpstreamAttempt(c)
	RecordOpsUpstreamAttempt(c, 20, 429, false)
	before := SnapshotTrafficConnection(c, first)
	third := beginGatewayUpstreamAttempt(c)
	RecordOpsUpstreamAttempt(c, 10, 200, false)
	got := SnapshotTrafficConnection(c, first)
	require.Len(t, got.RetryAttempts, 3)
	require.Equal(t, 503, got.RetryAttempts[0].StreamStatus)
	require.False(t, before.RetryAttempts[1].Discarded)
	for i, stamp := range []time.Time{first, second, third} {
		require.Equal(t, stamp.UnixMilli(), got.RetryAttempts[i].StartedAtMs)
		require.Equal(t, i < 2, got.RetryAttempts[i].Discarded)
	}
}

func TestQExtensionStreamTimeout(t *testing.T) {
	for _, tc := range []struct {
		done  bool
		cause error
	}{{false, context.DeadlineExceeded}, {false, context.Canceled}, {true, context.Canceled}} {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		data := `data: {"choices":[{"index":0,"delta":{"content":"ok"}}]}` + "\n\n"
		if tc.done {
			data += "data: [DONE]\n\n"
		}
		resp := &http.Response{Header: http.Header{}, Body: &openAIChatStreamReadErrorCloser{payload: []byte(data), err: tc.cause}}
		result, err := (&OpenAIGatewayService{cfg: rawChatCompletionsTestConfig()}).streamRawChatCompletions(c, resp, rawChatCompletionsTestAccount(), "m", "m", "m", nil, nil, time.Now(), 12)
		if tc.done {
			require.NoError(t, err)
		} else {
			require.Error(t, err)
		}
		require.NotNil(t, result)
		require.False(t, result.ClientDisconnect)
	}
}

func TestQExtensionUpstream(t *testing.T) {
	h := http.Header{"X-ReQuEsT-ID": {"r1"}, "Set-Cookie": {"secret"}}
	a := &Account{Extra: map[string]any{AccountExtraUpstreamRequestIDHeader: "@auto"}}
	require.NoError(t, ValidateUpstreamRequestIDHeaderExtra(a.Extra))
	require.Equal(t, "r1", UpstreamRequestIDFromHeaders(a, h))
	delete(h, "X-ReQuEsT-ID")
	require.Empty(t, UpstreamRequestIDFromHeaders(a, h))
	previous := &UpstreamBillingProbeSnapshot{Data: map[string]any{"resolved_rate_multiplier": 1.0}}
	current := &UpstreamBillingProbeSnapshot{Data: map[string]any{"resolved_rate_multiplier": 2.0}}
	now := time.Now()
	recordRateChange(previous, current, now)
	require.NotNil(t, current.PreviousRate)
	require.Equal(t, 1.0, *current.PreviousRate)
	next := &UpstreamBillingProbeSnapshot{Data: current.Data}
	recordRateChange(current, next, now.Add(25*time.Hour))
	require.Nil(t, next.PreviousRate)
	alert, err := readBalanceAlert(nil)
	require.NoError(t, err)
	require.False(t, alert.Enabled)
}
