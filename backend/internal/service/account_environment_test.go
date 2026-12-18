//go:build unit

package service

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestBrowserEnvironmentDefaults(t *testing.T) {
	old := runtimeExtensions.Swap(nil)
	t.Cleanup(func() { runtimeExtensions.Store(old) })
	ctx := t.Context()
	newAccount := func(platform, kind string, extra map[string]any) *Account {
		a := &Account{Platform: platform, Type: kind, Extra: extra}
		require.NoError(t, NormalizeBrowserIdentityRecord(ctx, nil, a))
		return a
	}
	existing := newAccount(PlatformGemini, AccountTypeOAuth, nil)
	require.Empty(t, existing.GetExtraString("browser_id_mode"))
	publishExtensionUpdates(map[string]string{extBrowserAuto: "true"})
	for _, platform := range []string{PlatformOpenAI, PlatformGemini, PlatformGrok, PlatformAnthropic, PlatformAntigravity} {
		a := newAccount(platform, AccountTypeOAuth, nil)
		require.Equal(t, "auto", a.GetExtraString("browser_id_mode"))
		require.NotEmpty(t, a.GetExtraString("browser_id_seed"))
		require.False(t, a.IsTLSFingerprintEnabled())
	}
	require.Equal(t, "auto", newAccount(PlatformAnthropic, AccountTypeSetupToken, nil).GetExtraString("browser_id_mode"))
	for _, kind := range []string{AccountTypeAPIKey, AccountTypeUpstream, AccountTypeCPR, AccountTypeBedrock, AccountTypeServiceAccount, "unknown"} {
		require.Empty(t, newAccount(PlatformGemini, kind, nil).GetExtraString("browser_id_mode"))
	}
	shadow := &Account{Platform: PlatformOpenAI, Type: AccountTypeOAuth, ParentAccountID: new(int64)}
	require.NoError(t, NormalizeBrowserIdentityRecord(ctx, nil, shadow))
	require.Empty(t, shadow.GetExtraString("browser_id_mode"))
	next := *existing
	require.NoError(t, NormalizeBrowserIdentityRecord(ctx, existing, &next))
	require.Empty(t, next.GetExtraString("browser_id_mode"))
	require.Equal(t, "off", newAccount(PlatformGrok, AccountTypeOAuth, map[string]any{"browser_id_mode": "off"}).GetExtraString("browser_id_mode"))
	publishExtensionUpdates(map[string]string{extBrowserIdentity: "false"})
	require.Empty(t, newAccount(PlatformGemini, AccountTypeOAuth, nil).GetExtraString("browser_id_mode"))
}

func TestBrowserEnvironmentBulkScope(t *testing.T) {
	old := runtimeExtensions.Swap(nil)
	t.Cleanup(func() { runtimeExtensions.Store(old) })
	repo := &longContextBillingRepoStub{accounts: []*Account{
		{ID: 1, Platform: PlatformGemini, Type: AccountTypeOAuth},
		{ID: 2, Platform: PlatformAnthropic, Type: AccountTypeSetupToken},
		{ID: 3, Platform: PlatformOpenAI, Type: AccountTypeAPIKey},
		{ID: 4, Platform: PlatformOpenAI, Type: AccountTypeOAuth, ParentAccountID: new(int64)},
		{ID: 5, Platform: PlatformGrok, Type: AccountTypeOAuth, Extra: map[string]any{"browser_id_handover_status": "pending"}},
	}}
	svc := &adminServiceImpl{accountRepo: repo}
	on, off := true, false
	patch := &AccountEnvironmentPatch{Browser: &on, TLS: &off}
	for _, combined := range []bool{false, true} {
		input := &BulkUpdateAccountsInput{AccountIDs: []int64{1, 2, 3, 4, 5}, Environment: patch}
		if combined {
			input.Priority = new(int)
		}
		result, err := svc.BulkUpdateAccounts(t.Context(), input)
		require.NoError(t, err)
		require.Equal(t, 3, result.EnvironmentSkipped)
		if combined {
			require.Equal(t, 5, result.Success)
		} else {
			require.Equal(t, []int64{1, 2}, result.SuccessIDs)
		}
	}
	result, err := svc.BulkUpdateAccounts(t.Context(), &BulkUpdateAccountsInput{AccountIDs: []int64{3, 4}, Environment: patch})
	require.NoError(t, err)
	require.Zero(t, result.Success)
	require.Equal(t, 2, result.EnvironmentSkipped)
	_, err = svc.BulkUpdateAccounts(t.Context(), &BulkUpdateAccountsInput{AccountIDs: []int64{1}, Environment: patch, Extra: map[string]any{"browser_id_seed": "ignored"}})
	require.Error(t, err)
	publishExtensionUpdates(map[string]string{extBrowserIdentity: "false"})
	_, err = svc.BulkUpdateAccounts(t.Context(), &BulkUpdateAccountsInput{AccountIDs: []int64{1}, Environment: patch})
	require.Error(t, err)
	require.Equal(t, 2, repo.bulkUpdateCalls)
}
