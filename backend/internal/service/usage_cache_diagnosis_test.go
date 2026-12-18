//go:build unit

package service

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestCacheDiagnosisRatesSignalsAndPrivacy(t *testing.T) {
	oldChannel, newChannel := int64(10), int64(20)
	prev := CacheDiagnosisRow{SessionID: "secret-session", AccountID: 1, ChannelID: &oldChannel, Model: "old", Input: 20, Read: 80, CreatedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	cur := CacheDiagnosisRow{SessionID: "secret-session", AccountID: 2, ChannelID: &newChannel, Model: "new", Input: 40, Read: 10, RetryCount: 2}
	got := DiagnoseUsageCache(CacheDiagnosisRows{Current: cur, Previous: &prev, CompactionBetween: true})
	require.Equal(t, "compared", got.Status)
	require.InDelta(t, 20, *got.CurrentRate, 1e-9)
	require.InDelta(t, 80, *got.PreviousRate, 1e-9)
	require.InDelta(t, 60, *got.DropPP, 1e-9)
	require.Equal(t, []string{"account_changed", "model_changed", "compaction", "context_shrank", "retried", "channel_changed"}, got.Signals)
	require.Nil(t, got.EstimatedExtraCost)
	raw, err := json.Marshal(got)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "secret-session")
	require.NotContains(t, string(raw), "account_id")
	require.NotContains(t, string(raw), "estimated_extra_cost")
}

func TestCacheDiagnosisStatusesAndComparability(t *testing.T) {
	base := CacheDiagnosisRow{SessionID: "valid", Input: 1, Read: 4}
	for _, tc := range []struct {
		name   string
		edit   func(*CacheDiagnosisRow)
		status string
	}{
		{"absent session", func(r *CacheDiagnosisRow) { r.SessionID = "" }, "no_session"},
		{"invalid session", func(r *CacheDiagnosisRow) { r.SessionID = "bad\nvalue" }, "no_session"},
		{"zero total", func(r *CacheDiagnosisRow) { r.Input = 0; r.Read = 0 }, "unavailable"},
		{"possible forced cache", func(r *CacheDiagnosisRow) { r.Input = 0 }, "unavailable"},
		{"negative tokens", func(r *CacheDiagnosisRow) { r.Input = -1 }, "unavailable"},
		{"missing tokens", func(r *CacheDiagnosisRow) { r.MissingTokens = true }, "unavailable"},
		{"image tokens", func(r *CacheDiagnosisRow) { r.ImageInput = 1 }, "unavailable"},
		{"video", func(r *CacheDiagnosisRow) { r.VideoCount = 1 }, "unavailable"},
		{"per request", func(r *CacheDiagnosisRow) { r.BillingMode = "per_request" }, "unavailable"},
		{"ttl override", func(r *CacheDiagnosisRow) { r.CacheTTLOverridden = true }, "unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := base
			tc.edit(&row)
			got := DiagnoseUsageCache(CacheDiagnosisRows{Current: row})
			require.Equal(t, tc.status, got.Status)
			require.Empty(t, got.Signals)
		})
	}
	require.Equal(t, "no_history", DiagnoseUsageCache(CacheDiagnosisRows{Current: base}).Status)
	invalid := base
	invalid.ImageCount = 1
	require.Equal(t, "unavailable", DiagnoseUsageCache(CacheDiagnosisRows{Current: base, Previous: &invalid}).Status)
	other := base
	other.SessionID = "different"
	require.Equal(t, "unavailable", DiagnoseUsageCache(CacheDiagnosisRows{Current: base, Previous: &other}).Status)
}

func TestCacheDiagnosisDilutionAndReadLoss(t *testing.T) {
	prev := CacheDiagnosisRow{SessionID: "x", Input: 1000, Read: 9000}
	cur := CacheDiagnosisRow{SessionID: "x", Input: 10000, Creation: 1000, Read: 9000}
	result := DiagnoseUsageCache(CacheDiagnosisRows{Previous: &prev, Current: cur})
	require.Equal(t, "context_dilution", result.Change)
	require.Len(t, result.Trend, 2)
	require.Equal(t, 90.0, result.Trend[0].Rate)
	require.Equal(t, 45.0, result.Trend[1].Rate)
	require.EqualValues(t, 11000, result.Trend[1].Miss)
	cur.Read = 0
	result = DiagnoseUsageCache(CacheDiagnosisRows{Previous: &prev, Current: cur})
	require.Equal(t, "read_decreased", result.Change)
	require.Zero(t, result.Trend[1].Read)
}

func TestCacheDiagnosisObservedModelAndZeroRate(t *testing.T) {
	prev := CacheDiagnosisRow{SessionID: "x", Model: "client-old", UpstreamModel: "actual", Input: 2, Read: 2}
	cur := CacheDiagnosisRow{SessionID: "x", Model: "client-new", UpstreamModel: "actual", Input: 4}
	got := DiagnoseUsageCache(CacheDiagnosisRows{Current: cur, Previous: &prev})
	require.Equal(t, "compared", got.Status)
	require.NotNil(t, got.CurrentRate)
	require.Zero(t, *got.CurrentRate)
	require.NotContains(t, got.Signals, "model_changed")
	raw, err := json.Marshal(got)
	require.NoError(t, err)
	require.Contains(t, string(raw), `"current_rate":0`)
}
