package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// sessionLimitReleaseCacheStub records conditional rollback attempts.
type sessionLimitReleaseCacheStub struct {
	SessionLimitCache

	unregistered map[int64][]string
	owner        string
	err          error
}

func newSessionLimitReleaseCacheStub() *sessionLimitReleaseCacheStub {
	return &sessionLimitReleaseCacheStub{
		unregistered: make(map[int64][]string),
	}
}

func (s *sessionLimitReleaseCacheStub) RegisterSessionWithOwner(_ context.Context, _ int64, _ string, _ int, _ time.Duration, owner string) (bool, bool, error) {
	s.owner = owner
	return true, true, s.err
}

func (s *sessionLimitReleaseCacheStub) UnregisterSessionIfOwner(_ context.Context, accountID int64, sessionUUID, owner string) error {
	if owner == "" || owner != s.owner {
		return nil
	}
	if s.err != nil {
		return s.err
	}
	s.unregistered[accountID] = append(s.unregistered[accountID], sessionUUID)
	return nil
}

func newSessionLimitTestAccount() *Account {
	return &Account{
		ID:       42,
		Platform: PlatformAnthropic,
		Type:     AccountTypeOAuth,
		Extra:    map[string]any{"max_sessions": 1},
	}
}

// TestReleaseAccountSession_ReleasesRegisteredSlot 验证：
// 对启用会话限制的 Anthropic OAuth 账号，ReleaseAccountSession 必须立即移除
// 该账号上注册的会话（不等待空闲超时）。
func TestReleaseAccountSession_ReleasesRegisteredSlot(t *testing.T) {
	cache := newSessionLimitReleaseCacheStub()
	svc := &GatewayService{sessionLimitCache: cache}
	shared := newSessionLimitTestAccount()
	acc := svc.checkAndRegisterSession(context.Background(), shared, "session-hash-1")
	require.NotEmpty(t, acc.sessionOwner)
	require.Empty(t, shared.sessionOwner)

	svc.ReleaseAccountSession(context.Background(), acc, "session-hash-1")

	require.Equal(t, []string{"session-hash-1"}, cache.unregistered[42],
		"应立即移除注册的会话槽")
}

func TestReleaseAccountSession_FailOpenHasNoOwner(t *testing.T) {
	cache := newSessionLimitReleaseCacheStub()
	svc := &GatewayService{sessionLimitCache: cache}
	ctx := context.Background()
	cache.err = errors.New("redis unavailable")
	acc := svc.checkAndRegisterSession(ctx, newSessionLimitTestAccount(), "session")
	require.NotNil(t, acc)
	require.Empty(t, acc.sessionOwner)
	cache.err = nil
	svc.ReleaseAccountSession(ctx, acc, "session")
	require.Empty(t, cache.unregistered)
}

type sessionRecheckCache struct {
	SchedulerCache
	latest *Account
}

func (s *sessionRecheckCache) GetAccount(context.Context, int64) (*Account, error) {
	return s.latest, nil
}

func TestReleaseAccountSession_ProfitRecheckKeepsOwnerLocal(t *testing.T) {
	cache := newSessionLimitReleaseCacheStub()
	selected := newSessionLimitTestAccount()
	latest := newSessionLimitTestAccount()
	latest.Name = "reloaded"
	rate := 1.0
	latest.RateMultiplier = &rate
	snapshot := NewSchedulerSnapshotService(&sessionRecheckCache{latest: latest}, nil, nil, nil, nil)
	svc := &GatewayService{sessionLimitCache: cache, schedulerSnapshot: snapshot}
	ctx := context.WithValue(context.Background(), openAIProfitControlGateCtxKey{}, &openAIProfitControlGate{
		platform: PlatformAnthropic, threshold: 2,
	})
	registered := svc.checkAndRegisterSession(ctx, selected, "session")
	account, vetoed, _ := svc.GatewayProfitControlVetoLatest(ctx, registered)
	require.False(t, vetoed)
	require.Equal(t, latest.Name, account.Name)
	require.Empty(t, latest.sessionOwner)
	svc.ReleaseAccountSession(ctx, account, "session")
	require.Equal(t, []string{"session"}, cache.unregistered[selected.ID])
}

// TestReleaseAccountSession_NoOpForInapplicableAccounts 验证：
// - 非 Anthropic OAuth/SetupToken 账号
// - 未启用 max_sessions 的账号
// - 空 sessionID
// 以上场景均为 no-op，不得触发 UnregisterSession。
func TestReleaseAccountSession_NoOpForInapplicableAccounts(t *testing.T) {
	apiKeyAcc := &Account{
		ID:       43,
		Platform: PlatformAnthropic,
		Type:     AccountTypeAPIKey,
		Extra:    map[string]any{"max_sessions": 1},
	}
	noLimitAcc := &Account{
		ID:       44,
		Platform: PlatformAnthropic,
		Type:     AccountTypeOAuth,
	}
	enabledAcc := newSessionLimitTestAccount()

	cases := []struct {
		name      string
		account   *Account
		sessionID string
	}{
		{"api_key_account", apiKeyAcc.withSessionOwner("owner"), "session-hash"},
		{"max_sessions_disabled", noLimitAcc.withSessionOwner("owner"), "session-hash"},
		{"empty_session_id", enabledAcc.withSessionOwner("owner"), ""},
		{"no_owner", enabledAcc, "session-hash"},
		{"nil_account", nil, "session-hash"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cache := newSessionLimitReleaseCacheStub()
			cache.owner = "owner"
			svc := &GatewayService{sessionLimitCache: cache}
			svc.ReleaseAccountSession(context.Background(), tc.account, tc.sessionID)
			require.Empty(t, cache.unregistered, "不适用账号不应触发释放")
		})
	}
}

// TestReleaseAccountSession_NilCacheAndErrorTolerance 验证：
// sessionLimitCache 不可用时 no-op；UnregisterSession 返回错误时不 panic（仅记录日志）。
func TestReleaseAccountSession_NilCacheAndErrorTolerance(t *testing.T) {
	// nil cache：no-op
	svc := &GatewayService{}
	svc.ReleaseAccountSession(context.Background(), newSessionLimitTestAccount().withSessionOwner("owner"), "session-hash")

	// 底层错误：不 panic
	cache := &sessionLimitReleaseCacheStub{owner: "owner", err: errors.New("redis down")}
	svc = &GatewayService{sessionLimitCache: cache}
	svc.ReleaseAccountSession(context.Background(), newSessionLimitTestAccount().withSessionOwner("owner"), "session-hash")
}

// TestReleaseAccountSession_Idempotent 验证释放操作幂等，可安全重复调用
// （failover 链上按次释放 + defer 兜底可能对同一账号重复释放）。
func TestReleaseAccountSession_Idempotent(t *testing.T) {
	cache := newSessionLimitReleaseCacheStub()
	svc := &GatewayService{sessionLimitCache: cache}
	acc := svc.checkAndRegisterSession(context.Background(), newSessionLimitTestAccount(), "session-hash")

	svc.ReleaseAccountSession(context.Background(), acc, "session-hash")
	svc.ReleaseAccountSession(context.Background(), acc, "session-hash")

	// Both attempts carry the same token. Redis decides whether it still owns the slot.
	require.Len(t, cache.unregistered[42], 2)
}
