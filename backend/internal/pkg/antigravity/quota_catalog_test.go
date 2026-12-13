package antigravity

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestQuotaCatalogProjectVariants(t *testing.T) {
	for _, project := range []string{`"test-project"`, `{"id":"test-project"}`} {
		var response LoadCodeAssistResponse
		require.NoError(t, json.Unmarshal([]byte(`{"cloudaicompanionProject":`+project+`,"paidTier":{"id":"g1-pro-tier"}}`), &response))
		require.Equal(t, "test-project", response.CloudAICompanionProject)
		require.Equal(t, "g1-pro-tier", response.GetTier())
	}
}

func TestQuotaCatalogOptionalQuotaAndSnakeCase(t *testing.T) {
	for _, body := range []string{`{}`, `{"remainingFraction":null}`} {
		var quota ModelQuotaInfo
		require.NoError(t, json.Unmarshal([]byte(body), &quota))
		require.True(t, quota.Unknown)
	}
	var quota ModelQuotaInfo
	require.NoError(t, json.Unmarshal([]byte(`{"remaining_fraction":0.125,"reset_time":"2026-11-01T00:00:00Z"}`), &quota))
	require.False(t, quota.Unknown)
	require.Equal(t, 0.125, quota.RemainingFraction)
	require.Equal(t, "2026-11-01T00:00:00Z", quota.ResetTime)
}
