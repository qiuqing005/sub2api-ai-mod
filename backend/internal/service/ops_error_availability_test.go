//go:build unit

package service

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestOpsAvailabilitySchedulerSummaries(t *testing.T) {
	stats := openAISelectionFilterStats{pool: 4}
	for _, reason := range []string{"quota_auto_pause_7d", "runtime_blocked", "runtime_blocked", "private_account_123"} {
		stats.exclude(reason)
	}
	err := noAvailableOpenAISelectionError("private (pool=777, filtered: excluded=777)", false, stats.summary("selection_order_exhausted"))
	require.Equal(t, &OpsSelectionSummary{
		Pool: 4, Stage: "selection_order_exhausted",
		Filtered: []OpsSelectionFilter{{"quota_auto_pause_7d", 1}, {"runtime_blocked", 2}},
	}, ParseSelectionSummary(fmt.Errorf("wrapped: %w", err)))

	generic := summarizeSelectionFailureStats(selectionFailureStats{
		Total: 5, Eligible: 1, Unschedulable: 2, ModelUnsupported: 2, SampleMappingIDs: []int64{999999},
	})
	require.Equal(t, &OpsSelectionSummary{
		Pool: 5, Eligible: 1,
		Filtered: []OpsSelectionFilter{{"not_schedulable", 2}, {"model_not_supported", 2}},
	}, ParseSelectionSummary(fmt.Errorf("%w supporting model: x (%s)", ErrNoAvailableAccounts, generic)))
	require.Equal(t, &OpsSelectionSummary{Pool: 0}, ParseSelectionSummary(noAvailableOpenAISelectionError("", false, "pool=0")))
	for _, input := range []string{
		"pool=1", "x (pool=-1)", "x (pool=8589934592)", "x (pool=2, filtered: excluded=1 excluded=1)",
		"x (pool=1, filtered: excluded=1 runtime_blocked=1)", "x (pool=2, filtered: excluded=oops)",
		"x (pool=3) (channel pricing restriction)",
	} {
		require.Nil(t, ParseSelectionSummary(errors.New(input)), input)
	}
}

func TestOpsAvailabilitySnapshot(t *testing.T) {
	ctx := context.Background()
	for _, platform := range []string{PlatformOpenAI, PlatformAnthropic} {
		t.Run(platform, func(t *testing.T) {
			repo, group := newCountingModelAvailabilityRepo()
			repo.accounts = nil
			for id := range 5 {
				repo.accounts = append(repo.accounts, retryAfterTestAccount(int64(id+1), platform, group, 2*time.Hour))
			}
			now := time.Now().UTC().Truncate(time.Second)
			early, late := now.Add(time.Hour), now.Add(3*time.Hour)
			repo.accounts[0].RateLimitResetAt = &early
			repo.accounts[0].OverloadUntil = &late
			repo.accounts[1].TempUnschedulableUntil = &late
			repo.accounts[2].Extra = map[string]any{modelRateLimitsKey: map[string]any{
				"claude-opus-4-8": map[string]any{"rate_limit_reset_at": late.Format(time.RFC3339)},
			}}
			repo.accounts[4].Credentials = map[string]any{"model_mapping": map[string]any{"other": "other"}}
			repo.accounts[4].RateLimitResetAt = &early
			var svc ModelAvailabilityDiagnoser = &GatewayService{accountRepo: repo, cfg: testConfig()}
			if platform == PlatformOpenAI {
				svc = &OpenAIGatewayService{accountRepo: repo, cfg: testConfig()}
			}
			diagnose := func() ModelAvailabilityDiagnosis {
				return svc.DiagnoseModelAvailabilityForPlatform(ctx, &group, "claude-opus-4-8", platform)
			}
			first := diagnose()
			require.Equal(t, ModelAvailabilitySnapshot{
				Configured: 5, ModelSupported: 4, RateLimited: 1, Overloaded: 1,
				TempUnschedulable: 1, ModelRateLimited: 1, ObservedAt: first.Snapshot.ObservedAt,
				EarliestRecoveryAt: repo.accounts[3].RateLimitResetAt.UTC(),
			}, first.Snapshot)
			require.Equal(t, DownstreamRetryAfterMaxSeconds(nil), first.RetryAfterSeconds)
			require.Equal(t, first, diagnose())
			require.EqualValues(t, 1, repo.calls.Load())
		})
	}
}

func TestOpsAvailabilityUnknownRecoveryAndPool(t *testing.T) {
	repo, group := newCountingModelAvailabilityRepo()
	repo.accounts = append(repo.accounts, repo.accounts[0])
	repo.accounts[1].ID = 2
	later := time.Now().Add(time.Hour)
	repo.accounts[1].RateLimitResetAt = &later
	diagnose := func() ModelAvailabilityDiagnosis {
		svc := &OpenAIGatewayService{accountRepo: repo, cfg: testConfig()}
		return svc.DiagnoseModelAvailabilityForPlatform(context.Background(), &group, "gpt-5", PlatformOpenAI)
	}
	mixed := diagnose()
	require.Equal(t, 1, mixed.Snapshot.Unknown)
	require.Equal(t, 1, mixed.Snapshot.RateLimited)
	require.Zero(t, mixed.Snapshot.EarliestRecoveryAt)
	require.Zero(t, mixed.RetryAfterSeconds)
	expiry := time.Now().Add(30 * time.Minute)
	repo.accounts[0].RateLimitResetAt = &later
	repo.accounts[0].ExpiresAt = &expiry
	repo.accounts[0].AutoPauseOnExpired = true
	blocked := diagnose()
	require.Equal(t, 1, blocked.Snapshot.Unknown)
	require.Zero(t, blocked.Snapshot.EarliestRecoveryAt)
	require.Equal(t, DownstreamRetryAfterMaxSeconds(nil), blocked.RetryAfterSeconds)
	repo.accounts[0].ExpiresAt = nil
	repo.accounts[0].Type = AccountTypeAPIKey
	repo.accounts[0].Extra = map[string]any{"quota_limit": 10.0, "quota_used": 10.0}
	overQuota := diagnose()
	require.Equal(t, 1, overQuota.Snapshot.Unknown)
	require.Zero(t, overQuota.Snapshot.EarliestRecoveryAt)
	require.Equal(t, blocked.RetryAfterSeconds, overQuota.RetryAfterSeconds)
	repo.accounts = nil
	empty := diagnose()
	require.NotZero(t, empty.Snapshot.ObservedAt)
	require.Zero(t, empty.Snapshot.Configured)
	repo.err = errors.New("unavailable")
	require.Zero(t, diagnose().Snapshot)
}

func TestOpsAvailabilityProtectsUpstreamDetailAndExpiredHint(t *testing.T) {
	now := time.Now()
	a := OpsRequestAvailability{Snapshot: ModelAvailabilitySnapshot{
		ObservedAt: now.Add(-time.Second), EarliestRecoveryAt: now.Add(-time.Millisecond),
	}}
	original := "original detail"
	input := &OpsInsertErrorLogInput{CreatedAt: now, StatusCode: 503, ErrorPhase: "routing", UpstreamErrorDetail: &original}
	a.Attach(input)
	require.Equal(t, "original detail", *input.UpstreamErrorDetail)
	input.UpstreamErrorDetail = nil
	a.Attach(input)
	require.NotNil(t, input.UpstreamErrorDetail)
	require.NotContains(t, *input.UpstreamErrorDetail, "earliest_recovery_at")
	require.NotZero(t, a.Snapshot.EarliestRecoveryAt)
}
