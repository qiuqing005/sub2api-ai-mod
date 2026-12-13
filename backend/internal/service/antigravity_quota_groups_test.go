//go:build unit

package service

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/antigravity"
	"github.com/stretchr/testify/require"
)

func quotaSummaryFixture() *antigravity.QuotaSummaryResponse {
	return &antigravity.QuotaSummaryResponse{Groups: []antigravity.QuotaSummaryGroup{
		{DisplayName: "Gemini Models", Description: "Models within this group: Gemini Flash, Gemini Pro",
			Buckets: []antigravity.QuotaSummaryBucket{
				{BucketID: "gemini-weekly", Window: "weekly", ResetTime: "2026-11-11T15:52:48Z", RemainingFraction: 0.75},
				{BucketID: "gemini-5h", Window: "5h", ResetTime: "2026-11-04T20:52:48Z", RemainingFraction: 0.4},
			}},
		{DisplayName: "Claude and GPT models",
			Buckets: []antigravity.QuotaSummaryBucket{
				{BucketID: "3p-5h", Window: "5h", RemainingFraction: 1},
				{BucketID: "3p-weekly", Window: "weekly", ResetTime: "bad-time", RemainingFraction: 1.2},
			}},
	}}
}

// fetchAvailableModels reports one fraction per model, whichever window is tighter, so the
// 5-hour and the weekly limit could not be told apart. The quota summary reports both.
func TestBuildQuotaGroups_SplitsFiveHourAndWeekly(t *testing.T) {
	groups := buildAntigravityQuotaGroups(quotaSummaryFixture(), nil)
	require.Len(t, groups, 2)

	gemini := groups[0]
	require.Equal(t, "gemini", gemini.ID)
	require.Equal(t, "Gemini Models", gemini.DisplayName)
	// Windows are ordered 5h first, then weekly, whatever order Google returns them in.
	require.Len(t, gemini.Buckets, 2)
	require.Equal(t, "5h", gemini.Buckets[0].Window)
	require.InDelta(t, 60.0, gemini.Buckets[0].Utilization, 0.001)
	require.Equal(t, "2026-11-04T20:52:48Z", gemini.Buckets[0].ResetsAt.UTC().Format(time.RFC3339))
	require.Equal(t, "weekly", gemini.Buckets[1].Window)
	require.InDelta(t, 25.0, gemini.Buckets[1].Utilization, 0.001)

	other := groups[1]
	require.Equal(t, "3p", other.ID)
	require.Nil(t, other.Buckets[0].ResetsAt, "an idle window has no reset time")
	require.Len(t, other.Buckets, 1, "invalid fractions must not masquerade as valid unused quota")
}

func TestBuildQuotaGroups_EmptyOrNil(t *testing.T) {
	require.Nil(t, buildAntigravityQuotaGroups(nil, nil))
	require.Nil(t, buildAntigravityQuotaGroups(&antigravity.QuotaSummaryResponse{}, nil))
	require.Nil(t, buildAntigravityQuotaGroups(&antigravity.QuotaSummaryResponse{Groups: []antigravity.QuotaSummaryGroup{{DisplayName: "x"}}}, nil),
		"a group without buckets is not shown")
}

func TestUsageInfo_QuotaGroupsJSON(t *testing.T) {
	info := &UsageInfo{AntigravityQuotaGroups: buildAntigravityQuotaGroups(quotaSummaryFixture(), nil)}
	raw, err := json.Marshal(info)
	require.NoError(t, err)
	var decoded map[string]any
	require.NoError(t, json.Unmarshal(raw, &decoded))
	groups, ok := decoded["antigravity_quota_groups"].([]any)
	require.True(t, ok, "antigravity_quota_groups must be in the JSON: %s", raw)
	first := groups[0].(map[string]any)
	require.Equal(t, "gemini", first["id"])
	window := first["buckets"].([]any)[0].(map[string]any)
	require.Equal(t, "5h", window["window"])
	require.Contains(t, window, "resets_at")
	require.Contains(t, window, "utilization")

	// Absent when there is no summary, so other platforms' JSON is unchanged.
	raw, err = json.Marshal(&UsageInfo{})
	require.NoError(t, err)
	require.NotContains(t, string(raw), "antigravity_quota_groups")
}
