//go:build unit

package service

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestGeminiFailedDeliveryCountsOnlyVisibleTextWithoutDeltaUsage(t *testing.T) {
	const fail = "event: response.failed\ndata: {\"response\":{\"status\":\"failed\",\"usage\":{\"input_tokens\":72,\"output_tokens\":1000}}}\n\n"
	const delta = "data: {\"choices\":[{\"delta\":{\"content\":\"%s\"}}]}\n\n"
	frame := func(text string) string { return strings.Replace(delta, "%s", text, 1) }
	for _, parts := range []string{frame("hello world"), frame("hel") + frame("lo ") + frame("world")} {
		_, result, err := replayGemini(t, APIProtocolChatCompletions, parts+fail, true, geminiReplayInput, nil, "gpt-4o")
		require.Error(t, err)
		require.Equal(t, 2, result.failedDelivery.outputTokens)
		require.Equal(t, 1000, result.Usage.OutputTokens)
		_, result, err = replayGemini(t, APIProtocolChatCompletions, parts+fail, true, geminiReplayInput, nil, "opaque-alias")
		require.Error(t, err)
		require.Zero(t, result.failedDelivery.outputTokens)
	}
	_, result, err := replayGemini(t, APIProtocolChatCompletions, frame("hello world")+"event: response.failed\ndata: {\"response\":{\"status\":\"failed\"}}\n\n", true, geminiReplayInput, nil, "gpt-4o")
	require.Error(t, err)
	require.Equal(t, 2, result.failedDelivery.outputTokens)
	require.Zero(t, result.Usage.OutputTokens)
	// A real delivery with no upstream cost report still belongs to the
	// subscription; never debit the user's separate cash balance as a fallback.
	logs := &openAIRecordUsageLogRepoStub{}
	billing := &openAIRecordUsageBillingRepoStub{}
	svc := newGatewayRecordUsageServiceWithBillingRepoForTest(logs, billing, nil, nil)
	result.Model, result.UpstreamModel = "claude-sonnet-4", "claude-sonnet-4"
	in := &RecordUsageInput{Result: result, User: &User{ID: 4}, Account: &Account{ID: 6},
		APIKey: &APIKey{ID: 8, Group: &Group{SubscriptionType: SubscriptionTypeSubscription}}, Subscription: &UserSubscription{ID: 1}}
	require.NoError(t, svc.RecordUsage(context.Background(), in))
	require.Positive(t, billing.lastCmd.SubscriptionCost)
	require.Zero(t, billing.lastCmd.BalanceCost)
	require.Zero(t, billing.lastCmd.AccountQuotaCost)
	require.Zero(t, logs.lastLog.OutputTokens, "unreported upstream usage must not be fabricated")
}

func TestGeminiFailedDeliverySettlement(t *testing.T) {
	const answer = "data: {\"choices\":[{\"delta\":{\"content\":\"visible\"}}],\"usage\":{\"prompt_tokens\":60,\"completion_tokens\":4,\"completion_tokens_details\":{\"reasoning_tokens\":1}}}\n\n"
	const tool = "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"name\":\"lookup\",\"arguments\":\"{\"}}]}}],\"usage\":{\"prompt_tokens\":60,\"completion_tokens\":7}}\n\n"
	const fail = "event: response.failed\ndata: {\"response\":{\"status\":\"failed\",\"usage\":{\"input_tokens\":60,\"output_tokens\":40}}}\n\n"
	const prelude = "event: error\ndata: {\"error\":{\"message\":\"retrying\"}}\n\n"
	const thought = "data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"hidden\"}}],\"usage\":{\"completion_tokens\":18}}\n\n"
	const mixed = "data: {\"choices\":[{\"delta\":{\"content\":\"visible\"}}],\"usage\":{\"completion_tokens\":21}}\n\n"
	const done = "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"length\"}]}\n\ndata: [DONE]\n\n"
	for _, tc := range []struct {
		name, wire string
		proven     int
	}{
		{"before answer", ": keep-alive\n\n" + fail, 0},
		{"partial answer", answer + fail, 3},
		{"queued arguments", tool + fail, 0},
		{"partial answer and unsent arguments", answer + tool + fail, 3},
		{"only thought without breakdown", thought + fail, 0},
		{"indivisible hidden and visible tokens", thought + mixed + fail, 0},
	} {
		for _, sub := range []bool{false, true} {
			t.Run(tc.name+map[bool]string{true: "/subscription", false: "/balance"}[sub], func(t *testing.T) {
				_, result, err := replayGemini(t, APIProtocolChatCompletions, tc.wire, true, geminiReplayInput, nil)
				require.Error(t, err)
				require.True(t, result.HasFailedDeliveryReceipt())
				require.Equal(t, tc.proven, result.failedDelivery.outputTokens)
				require.Equal(t, 40, result.Usage.OutputTokens)
				result.Model, result.UpstreamModel, result.RequestID = "claude-sonnet-4", "claude-sonnet-4", "test-explicit-failure"
				logs := &openAIRecordUsageLogRepoStub{}
				billing := &openAIRecordUsageBillingRepoStub{}
				svc := newGatewayRecordUsageServiceWithBillingRepoForTest(logs, billing, nil, nil)
				gid := int64(12)
				in := &RecordUsageInput{Result: result, APIKey: &APIKey{ID: 2, Quota: 100, GroupID: &gid, Group: &Group{ID: gid, RateMultiplier: 2}},
					User: &User{ID: 1}, Account: &Account{ID: 3, Type: AccountTypeAPIKey, Extra: map[string]any{"quota_limit": 100.0}},
					APIKeyService: &openAIRecordUsageAPIKeyQuotaStub{}}
				if sub {
					in.Subscription = &UserSubscription{ID: 5}
					in.APIKey.Group.SubscriptionType = SubscriptionTypeSubscription
				}
				require.NoError(t, svc.RecordUsage(context.Background(), in))
				want := logs.lastLog.OutputCost * 2 * float64(tc.proven) / 40
				require.Positive(t, logs.lastLog.OutputCost)
				require.InDelta(t, want, logs.lastLog.ActualCost, 1e-12)
				cmd := billing.lastCmd
				if sub {
					require.Zero(t, cmd.BalanceCost)
					require.InDelta(t, want, cmd.SubscriptionCost, 1e-12)
				} else {
					require.Zero(t, cmd.SubscriptionCost)
					require.InDelta(t, want, cmd.BalanceCost, 1e-12)
				}
				require.InDelta(t, want, cmd.APIKeyQuotaCost, 1e-12)
				require.Greater(t, cmd.AccountQuotaCost, want)
				require.Equal(t, 1, billing.calls)
			})
		}
	}
	for _, wire := range []string{answer + done, prelude + answer + done,
		answer + "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"content_filter\"}]}\n\ndata: [DONE]\n\n"} {
		_, result, err := replayGemini(t, APIProtocolChatCompletions, wire, true, geminiReplayInput, nil)
		require.NoError(t, err)
		require.False(t, result.HasFailedDeliveryReceipt())
	}
	_, result, err := replayGemini(t, APIProtocolChatCompletions, prelude+answer, true, geminiReplayInput, nil)
	require.Error(t, err)
	require.False(t, result.HasFailedDeliveryReceipt(), "unexpected EOF is not an explicit upstream failure")
}
