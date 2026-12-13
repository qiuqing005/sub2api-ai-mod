//go:build unit

package service

import (
	"context"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/stretchr/testify/require"
)

func TestClaudeSizeNoticeBillingIsCustomerFreeAndAccountCostIsReal(t *testing.T) {
	for _, subscription := range []bool{false, true} {
		t.Run(map[bool]string{false: "balance", true: "subscription"}[subscription], func(t *testing.T) {
			logs := &openAIRecordUsageLogRepoStub{}
			billing := &openAIRecordUsageBillingRepoStub{}
			svc := newGatewayRecordUsageServiceWithBillingRepoForTest(logs, billing, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{})
			groupID := int64(33)
			input := &RecordUsageInput{
				Result: &ForwardResult{RequestID: ClaudeSizeNoticeUsagePrefix + "test-1", Model: "claude-sonnet-4", Usage: ClaudeUsage{InputTokens: 120, OutputTokens: 40}, Duration: time.Second},
				APIKey: &APIKey{ID: 1, UserID: 2, Quota: 100, GroupID: &groupID, Group: &Group{ID: groupID, RateMultiplier: 2}},
				User:   &User{ID: 2}, Account: &Account{ID: 9, Type: AccountTypeAPIKey, Platform: PlatformAnthropic, Extra: map[string]any{"quota_limit": 100.0}},
			}
			if subscription {
				input.Subscription = &UserSubscription{ID: 7}
				input.APIKey.Group.SubscriptionType = SubscriptionTypeSubscription
			}
			ctx := context.WithValue(context.Background(), ctxkey.ClientRequestID, "original-rejected-request")
			require.NoError(t, svc.RecordClaudeSizeNoticeUsage(ctx, input))
			require.NotNil(t, billing.lastCmd)
			require.Equal(t, input.Result.RequestID, billing.lastCmd.RequestID)
			require.Zero(t, billing.lastCmd.BalanceCost)
			require.Zero(t, billing.lastCmd.SubscriptionCost)
			require.Zero(t, billing.lastCmd.APIKeyQuotaCost)
			require.Zero(t, billing.lastCmd.APIKeyRateLimitCost)
			require.Greater(t, logs.lastLog.TotalCost, 0.0)
			require.Greater(t, billing.lastCmd.AccountQuotaCost, 0.0, "real account quota is still consumed")
			require.Zero(t, logs.lastLog.ActualCost)
			require.Zero(t, logs.lastLog.RateMultiplier)
			require.Equal(t, 120, logs.lastLog.InputTokens)
			require.Nil(t, logs.lastLog.FirstTokenMs)
			input.Result.RequestID = "ordinary"
			require.Error(t, svc.RecordClaudeSizeNoticeUsage(ctx, input))
			require.NoError(t, svc.RecordUsage(ctx, input))
			require.Greater(t, logs.lastLog.ActualCost, 0.0, "normal usage remains billed")
		})
	}
}
