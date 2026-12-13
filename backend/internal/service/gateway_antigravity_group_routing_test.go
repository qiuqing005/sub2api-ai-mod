//go:build unit

package service

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAntigravityGroupSchedulingKeepsItsPlatformWithoutMixedOptIn(t *testing.T) {
	for _, model := range []string{"gemini-3.8-flash", "gemini-3.8-flash-high", "gemini-3-flash", "claude-sonnet-4-5"} {
		for _, loadBatch := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/load_batch_%t", model, loadBatch), func(t *testing.T) {
				groupID := int64(16)
				account := Account{
					ID: 51, Platform: PlatformAntigravity, Type: AccountTypeOAuth,
					Status: StatusActive, Schedulable: true, Concurrency: 10,
					AccountGroups: []AccountGroup{{GroupID: groupID}},
				}
				require.False(t, account.IsMixedSchedulingEnabled())
				repo := &mockAccountRepoForPlatform{
					accounts: []Account{account}, accountsByID: map[int64]*Account{51: &account},
				}
				group := &Group{ID: groupID, Platform: PlatformAntigravity, Status: StatusActive, Hydrated: true}
				cfg := testConfig()
				cfg.Gateway.Scheduling.LoadBatchEnabled = loadBatch
				resolver := NewCompositeRouteResolver(nil)
				svc := &GatewayService{
					accountRepo: repo, groupRepo: &compositeMixedGroupRepo{group: group},
					cfg: cfg, cache: &mockGatewayCacheForPlatform{}, compositeResolver: resolver,
					concurrencyService: NewConcurrencyService(&mockConcurrencyCache{}),
				}
				resolver.SetModelOwnershipResolver(svc.resolveCompositeModelOwnership)
				resolver.SetGroupPlatformResolver(svc.resolveCompositeGroupPlatform)

				selection, err := svc.SelectAccountWithLoadAwareness(context.Background(), &groupID, "", model, nil, "", 0)
				require.NoError(t, err, "An Antigravity group must not require cross-platform mixed scheduling to use its own accounts")
				require.NotNil(t, selection)
				require.Equal(t, int64(51), selection.Account.ID)
				require.Equal(t, PlatformAntigravity, selection.Account.Platform)
				if selection.ReleaseFunc != nil {
					selection.ReleaseFunc()
				}
			})
		}
	}
}

func TestGatewayAntigravityDetectorPreservesNativeProviderRouting(t *testing.T) {
	for _, tc := range []struct {
		platform string
		model    string
		matched  bool
	}{
		{PlatformAntigravity, "gemini-3.8-flash", false},
		{PlatformAntigravity, "claude-sonnet-4-5", false},
		{PlatformAnthropic, "gpt-5", true},
		{PlatformOpenAI, "grok-4.3", true},
		{PlatformAntigravity, "gpt-5", true},
		{PlatformGemini, "gemini-3-flash", true},
		{PlatformAnthropic, "claude-sonnet-4-5", true},
		{PlatformComposite, "gemini-3.8-flash", true},
	} {
		t.Run(tc.platform+"/"+tc.model, func(t *testing.T) {
			svc := &GatewayService{compositeResolver: NewCompositeRouteResolver(nil)}
			group := &Group{ID: 16, Platform: tc.platform}
			_, matched, err := svc.resolveCompositeRouteDecision(context.Background(), group, tc.model, CompositeRouteEndpointChatCompletions)
			require.NoError(t, err)
			require.Equal(t, tc.matched, matched)
		})
	}
}

func TestGatewayAntigravityGroupKeepsProvenCrossPlatformOwnership(t *testing.T) {
	for _, nativeModel := range []bool{false, true} {
		t.Run(fmt.Sprintf("native_%t", nativeModel), func(t *testing.T) {
			resolver := NewCompositeRouteResolver(nil)
			resolver.SetModelOwnershipResolver(func(context.Context, int64, string) (CompositeModelOwnership, error) {
				return CompositeModelOwnership{Matched: true, TargetPlatform: PlatformGemini, NativeModel: nativeModel}, nil
			})
			svc := &GatewayService{compositeResolver: resolver}
			group := &Group{ID: 16, Platform: PlatformAntigravity}
			decision, matched, err := svc.resolveCompositeRouteDecision(context.Background(), group, "gemini-3-flash", CompositeRouteEndpointChatCompletions)
			require.NoError(t, err)
			require.True(t, matched)
			require.Equal(t, PlatformGemini, decision.TargetPlatform)
		})
	}
}
