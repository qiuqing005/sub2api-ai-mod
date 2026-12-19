//go:build unit

package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestOAuthRefreshStaleFailure(t *testing.T) {
	for _, failure := range []string{"refresh_token_reused", "refresh_token_invalidated", "network timeout"} {
		for _, race := range []string{"reauthorized", "proxy-changed", "proxy-repaired", "write-error", "unchanged"} {
			t.Run(failure+"/"+race, func(t *testing.T) {
				account := openAIRefreshTestAccount()
				proxyID := int64(17)
				account.ProxyID = &proxyID
				account.Proxy = &Proxy{ID: proxyID, Status: StatusActive}
				repo := &tokenRefreshAccountRepo{snapshotReads: true}
				current := snapshotOAuthRefreshAccount(account)
				repo.accountsByID = map[int64]*Account{account.ID: current}
				invalidator := &tokenCacheInvalidatorStub{}
				blocker := &tokenRefreshRuntimeBlocker{}
				svc, _ := buildPathAService(repo, &mockTokenCacheForRefreshAPI{lockResult: true}, invalidator)
				svc.SetAccountRuntimeBlocker(blocker)
				exec := &refreshAPIExecutorStub{needsRefresh: true, err: errors.New(failure)}
				writeErr := errors.New("outbox failed")
				switch race {
				case "reauthorized":
					exec.onRefresh = func() {
						current.Credentials = map[string]any{"access_token": "replacement", "refresh_token": "replacement", "_token_version": int64(2)}
					}
				case "proxy-changed":
					repo.beforeRefreshMutation = func() { *current.ProxyID = 19 }
				case "proxy-repaired":
					repo.beforeRefreshMutation = func() { current.Proxy.UpdatedAt = time.Now() }
				case "write-error":
					repo.setErrorErr, repo.setTempUnschedErr = writeErr, writeErr
				}
				err := svc.refreshWithRetry(context.Background(), account, exec, exec, time.Hour)
				require.Error(t, err)
				if race == "unchanged" {
					require.Equal(t, 1, blocker.blockCalls)
					if failure == "network timeout" {
						require.Equal(t, 1, repo.setTempUnschedCalls)
						require.Zero(t, invalidator.calls)
					} else {
						require.Equal(t, 1, repo.setErrorCalls)
						require.Equal(t, 1, invalidator.calls)
					}
					return
				}
				if race == "write-error" {
					require.ErrorIs(t, err, writeErr)
				} else {
					require.ErrorIs(t, err, errRefreshSkipped)
					require.Zero(t, repo.setErrorCalls+repo.setTempUnschedCalls)
				}
				require.Zero(t, invalidator.calls+blocker.blockCalls+repo.updateExtraCalls)
				if race == "reauthorized" {
					require.Equal(t, int64(2), current.Credentials["_token_version"])
				}
			})
		}
	}
}

func TestOAuthRefreshFailureRequiresAttempt(t *testing.T) {
	account := openAIRefreshTestAccount()
	repo := &tokenRefreshAccountRepo{snapshotReads: true}
	repo.accountsByID = map[int64]*Account{account.ID: snapshotOAuthRefreshAccount(account)}
	svc, refresher := buildPathAService(repo, nil, &tokenCacheInvalidatorStub{})
	gate := &rejectedRefreshAttemptGate{err: context.DeadlineExceeded}
	for _, executor := range []OAuthRefreshExecutor{refresher, nil} {
		err := svc.refreshWithRetryWithRateGate(context.Background(), account, refresher, executor, time.Hour, gate)
		require.ErrorIs(t, err, context.DeadlineExceeded)
	}
	require.Zero(t, refresher.calls)
	require.Zero(t, repo.setErrorCalls+repo.setTempUnschedCalls)
}

func TestOAuthRefreshDirectFailureUsesOriginalSnapshot(t *testing.T) {
	current := openAIRefreshTestAccount()
	current.Credentials["nested"] = []any{map[string]any{"id": "first"}}
	repo := &tokenRefreshAccountRepo{}
	repo.accountsByID = map[int64]*Account{current.ID: current}
	svc, _ := buildPathAService(repo, nil, &tokenCacheInvalidatorStub{})
	exec := &refreshAPIExecutorStub{err: errors.New("refresh_token_reused"), onRefresh: func() {
		current.Credentials["nested"].([]any)[0].(map[string]any)["id"] = "second"
	}}
	require.ErrorIs(t, svc.refreshWithRetry(context.Background(), current, exec, nil, time.Hour), errRefreshSkipped)
	require.Zero(t, repo.setErrorCalls)
}

func TestOAuthRefreshCooldownAndSnapshot(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
		clear        bool
	}{
		{"403", `{"status_code":403,"error_message":"temporarily unavailable"}`, false},
		{"429", `{"status_code":429,"error_message":"OAuth 401: old"}`, false},
		{"unknown", "operator hold", false},
		{"empty", "", false},
		{"401", `{"status_code":401}`, true},
		{"plain", "OAuth 401: unauthorized", true},
		{"default", "Authentication failed (401): invalid or expired credentials", true},
		{"exhausted", "token refresh retry exhausted: timeout", true},
		{"request", "token refresh failed on request path: timeout", true},
		{"changed", "OAuth 401: expired", false},
		{"failed", "OAuth 401: expired", false},
		{"no-token", "OAuth 401: expired", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			account := openAIRefreshTestAccount()
			until := time.Now().Add(time.Hour)
			account.TempUnschedulableUntil = &until
			account.TempUnschedulableReason = tc.reason
			current := snapshotOAuthRefreshAccount(account)
			repo := &tokenRefreshAccountRepo{snapshotReads: true}
			repo.accountsByID = map[int64]*Account{account.ID: current}
			svc, refresher := buildPathAService(repo, nil, &tokenCacheInvalidatorStub{})
			scheduler := &tokenRefreshSchedulerCache{}
			cache := &tempUnschedCacheStub{}
			blocker := &tokenRefreshRuntimeBlocker{}
			svc.schedulerCache, svc.tempUnschedCache, svc.runtimeBlocker = scheduler, cache, blocker
			refresher.credentials["refresh_token"] = "rotated"
			switch tc.name {
			case "changed":
				repo.beforeRefreshMutation = func() { current.TempUnschedulableReason = `{"status_code":403}` }
			case "failed":
				repo.clearCooldownErr = errors.New("write unavailable")
			case "no-token":
				refresher.credentials = nil
			}
			require.NoError(t, svc.refreshWithRetry(context.Background(), account, refresher, refresher, time.Hour))
			require.Equal(t, 1, scheduler.setAccountCalls)
			require.Equal(t, current.Credentials, scheduler.lastAccount.Credentials)
			require.Equal(t, current.TempUnschedulableReason, scheduler.lastAccount.TempUnschedulableReason)
			require.Equal(t, current.TempUnschedulableUntil, scheduler.lastAccount.TempUnschedulableUntil)
			if tc.clear {
				require.Nil(t, scheduler.lastAccount.TempUnschedulableUntil)
				require.Empty(t, scheduler.lastAccount.TempUnschedulableReason)
				require.Equal(t, 1, repo.clearTempCalls)
				require.Equal(t, 1, cache.deleteCalls)
				require.Equal(t, 1, blocker.clearCalls)
			} else {
				require.Equal(t, &until, scheduler.lastAccount.TempUnschedulableUntil)
				require.Zero(t, repo.clearTempCalls+cache.deleteCalls+blocker.clearCalls)
			}
		})
	}
}

// Interleave a scheduler write between the credential CAS and its durable read.
type cooldownRereadRepo struct {
	*tokenRefreshAccountRepo
	afterCAS func(*Account)
}

func (r *cooldownRereadRepo) GetByID(ctx context.Context, id int64) (*Account, error) {
	if r.updateCredentialsCalls > 0 && r.afterCAS != nil {
		r.afterCAS(r.accountsByID[id])
		r.afterCAS = nil
	}
	return r.tokenRefreshAccountRepo.GetByID(ctx, id)
}

func TestOAuthRefreshCooldownCASOwnership(t *testing.T) {
	for _, path := range []string{"openai", "openai-direct", "grok"} {
		for _, race := range []string{"unchanged", "new-401", "extended", "new-reason", "reauthorized"} {
			t.Run(path+"/"+race, func(t *testing.T) {
				current := openAIRefreshTestAccount()
				if path == "grok" {
					current.Platform = PlatformGrok
				}
				until := time.Now().Add(time.Hour)
				if race != "new-401" {
					current.TempUnschedulableUntil = &until
					current.TempUnschedulableReason = "OAuth 401: expired"
				}
				candidate := snapshotOAuthRefreshAccount(current)
				if path != "openai-direct" {
					// The executor uses the locked read, not the scheduling candidate.
					candidate.TempUnschedulableUntil = nil
					candidate.TempUnschedulableReason = ""
				}
				base := &tokenRefreshAccountRepo{snapshotReads: true}
				base.accountsByID = map[int64]*Account{current.ID: current}
				repo := &cooldownRereadRepo{tokenRefreshAccountRepo: base, afterCAS: func(a *Account) {
					require.Equal(t, "rotated", a.GetCredential("refresh_token"))
					switch race {
					case "new-401":
						a.TempUnschedulableUntil, a.TempUnschedulableReason = &until, "OAuth 401: new"
					case "extended":
						later := until.Add(time.Minute)
						a.TempUnschedulableUntil = &later
					case "new-reason":
						a.TempUnschedulableReason = `{"status_code":401,"error_message":"new"}`
					case "reauthorized":
						a.Credentials = map[string]any{"access_token": "other", "refresh_token": "other"}
					}
				}}
				svc, refresher := buildPathAService(base, nil, &tokenCacheInvalidatorStub{})
				svc.accountRepo = repo
				svc.SetRefreshAPI(NewOAuthRefreshAPI(repo, nil))
				var executor OAuthRefreshExecutor = refresher
				if path == "openai-direct" {
					executor = nil
				}
				refresher.credentials["refresh_token"] = "rotated"
				cache, blocker := &tempUnschedCacheStub{}, &tokenRefreshRuntimeBlocker{}
				scheduler := &tokenRefreshSchedulerCache{}
				svc.tempUnschedCache, svc.runtimeBlocker, svc.schedulerCache = cache, blocker, scheduler
				require.NoError(t, svc.refreshWithRetry(context.Background(), candidate, refresher, executor, time.Hour))
				require.Equal(t, 1, repo.conditionalSuccessCalls+repo.openAISuccessCASCalls)
				require.Nil(t, repo.afterCAS)
				require.Equal(t, current.Credentials, scheduler.lastAccount.Credentials)
				require.Equal(t, current.TempUnschedulableUntil, scheduler.lastAccount.TempUnschedulableUntil)
				require.Equal(t, current.TempUnschedulableReason, scheduler.lastAccount.TempUnschedulableReason)
				if race == "unchanged" {
					require.Nil(t, current.TempUnschedulableUntil)
					require.Equal(t, 1, repo.clearTempCalls)
					require.Equal(t, 1, cache.deleteCalls)
					require.Equal(t, 1, blocker.clearCalls)
				} else {
					require.NotNil(t, current.TempUnschedulableUntil)
					require.Zero(t, repo.clearTempCalls+cache.deleteCalls+blocker.clearCalls)
				}
			})
		}
	}
}

func TestOAuthRefreshCooldownAfterSettingsRebase(t *testing.T) {
	current := openAIRefreshTestAccount()
	until := time.Now().Add(time.Minute)
	current.TempUnschedulableUntil, current.TempUnschedulableReason = &until, "OAuth 401: expired"
	repo := &tokenRefreshAccountRepo{snapshotReads: true}
	repo.accountsByID = map[int64]*Account{current.ID: current}
	svc, _ := buildPathAService(repo, nil, &tokenCacheInvalidatorStub{})
	exec := &refreshAPIExecutorStub{
		needsRefresh: true,
		credentials:  map[string]any{"access_token": "fresh", "refresh_token": "rotated"},
		onRefresh:    func() { current.Credentials["setting"] = "edited" },
	}
	require.NoError(t, svc.refreshWithRetry(context.Background(), snapshotOAuthRefreshAccount(current), exec, exec, time.Hour))
	require.Equal(t, 1, exec.refreshCalls)
	require.Equal(t, 2, repo.openAISuccessCASCalls)
	require.Equal(t, "edited", current.GetCredential("setting"))
	require.Equal(t, "rotated", current.GetCredential("refresh_token"))
	require.Equal(t, 1, repo.clearTempCalls)
	require.Nil(t, current.TempUnschedulableUntil)
}

func TestOAuthRefreshRequestPathStaleFailure(t *testing.T) {
	account := openAIRefreshTestAccount()
	repo := &tokenRefreshAccountRepo{snapshotReads: true}
	repo.accountsByID = map[int64]*Account{account.ID: snapshotOAuthRefreshAccount(account)}
	delete(account.Credentials, "refresh_token")
	account.Credentials["expires_at"] = time.Now().Add(-time.Hour).Format(time.RFC3339)
	cache := &refreshAPICacheStub{}
	provider := NewOpenAITokenProvider(repo, cache, nil)
	blocker := &tokenRefreshRuntimeBlocker{}
	provider.SetAccountRuntimeBlocker(blocker)
	_, err := provider.GetAccessToken(context.Background(), account)
	require.Error(t, err)
	require.Zero(t, repo.setErrorCalls+blocker.blockCalls+cache.deleteCalls)

	current := repo.accountsByID[account.ID]
	current.Platform = PlatformAntigravity
	ag := NewAntigravityTokenProvider(repo, nil, nil)
	temp := &tempUnschedCacheStub{}
	ag.SetTempUnschedCache(temp)
	exec := &refreshAPIExecutorStub{needsRefresh: true, err: errors.New("network timeout"), onRefresh: func() {
		current.Credentials["_token_version"] = int64(2)
	}}
	ag.SetRefreshAPI(NewOAuthRefreshAPI(repo, nil), exec)
	_, err = ag.GetAccessToken(context.Background(), snapshotOAuthRefreshAccount(current))
	require.Error(t, err)
	require.Equal(t, 1, exec.refreshCalls)
	require.Zero(t, temp.setCalls+repo.setTempUnschedCalls)
}

func TestOAuthRefreshRuntimeCooldownGeneration(t *testing.T) {
	for _, newer := range []bool{false, true} {
		repo := &tokenRefreshAccountRepo{}
		gateway := &OpenAIGatewayService{}
		svc := &TokenRefreshService{accountRepo: repo, runtimeBlocker: gateway}
		account := openAIRefreshTestAccount()
		until := time.Now().Add(time.Minute)
		account.TempUnschedulableUntil = &until
		account.TempUnschedulableReason = "OAuth 401: expired"
		gateway.BlockAccountScheduling(account, until, "oauth_401")
		if newer {
			repo.beforeRefreshMutation = func() {
				gateway.BlockAccountScheduling(account, until, "openai_403_temp")
			}
		}
		svc.clearOAuthRefreshCooldown(context.Background(), account, snapshotOAuthRefreshAccount(account), account.Credentials)
		require.Equal(t, newer, gateway.peekOpenAIAccountRuntimeBlock(account).blocked)
	}
}
