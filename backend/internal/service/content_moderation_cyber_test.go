package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/stretchr/testify/require"
)

// cyberOrderingTestRepo records the sequence of repo calls to verify F7 ordering.
type cyberOrderingTestRepo struct {
	mu         sync.Mutex
	calls      []string
	emailSents []bool // EmailSent value captured at each CreateLog call
}

func (r *cyberOrderingTestRepo) CreateLog(ctx context.Context, log *ContentModerationLog) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, "create")
	if log != nil {
		r.emailSents = append(r.emailSents, log.EmailSent)
		log.ID = 1 // simulate DB-assigned ID so UpdateLogEmailSent guard passes
	}
	return nil
}

func (r *cyberOrderingTestRepo) UpdateLogEmailSent(ctx context.Context, id int64, sent bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, "update_email_sent")
	return nil
}

func (r *cyberOrderingTestRepo) SearchModerationAccounts(context.Context, ContentModerationAccountSearchFilter) ([]ContentModerationExcludedAccount, error) {
	return []ContentModerationExcludedAccount{}, nil
}

func (r *cyberOrderingTestRepo) ListModerationAccountsByIDs(context.Context, []int64) ([]ContentModerationExcludedAccount, error) {
	return []ContentModerationExcludedAccount{}, nil
}

func (r *cyberOrderingTestRepo) ListLogs(ctx context.Context, filter ContentModerationLogFilter) ([]ContentModerationLog, *pagination.PaginationResult, error) {
	return nil, nil, nil
}

func (r *cyberOrderingTestRepo) GetLogInput(ctx context.Context, id int64) (*ContentModerationLogInput, error) {
	return nil, nil
}

func (r *cyberOrderingTestRepo) CountFlaggedByUserSince(ctx context.Context, userID int64, since time.Time, excludeCyberPolicy bool) (int, error) {
	return 0, nil
}

func (r *cyberOrderingTestRepo) CleanupExpiredLogs(ctx context.Context, hitBefore time.Time, nonHitBefore time.Time) (*ContentModerationCleanupResult, error) {
	return &ContentModerationCleanupResult{}, nil
}

func (r *cyberOrderingTestRepo) CleanupExpiredCyberRawInput(ctx context.Context, before time.Time) (int64, error) {
	return 0, nil
}

func (r *cyberOrderingTestRepo) snapshot() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, len(r.calls))
	copy(out, r.calls)
	return out
}

func (r *cyberOrderingTestRepo) snapshotEmailSents() []bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]bool, len(r.emailSents))
	copy(out, r.emailSents)
	return out
}

func TestRecordCyberPolicyEvent_DisabledWhenRiskControlOff(t *testing.T) {
	repo := &contentModerationTestRepo{}
	svc := NewContentModerationService(
		&contentModerationTestSettingRepo{values: map[string]string{
			SettingKeyRiskControlEnabled: "false",
		}},
		repo,
		nil,
		nil,
		nil,
		nil,
		nil,
		nil,
	)
	t.Cleanup(svc.Stop)

	svc.RecordCyberPolicyEvent(context.Background(), CyberPolicyRecordInput{
		UserID:          1,
		UserEmail:       "u@x.com",
		Model:           "gpt-5",
		Endpoint:        "/v1/responses",
		UpstreamMessage: "flagged",
		UpstreamBody:    `{"error":{"code":"cyber_policy"}}`,
		UpstreamStatus:  400,
	})

	require.Empty(t, repo.snapshotLogs(), "CreateLog must NOT be called when risk_control_enabled is off")
}

func TestRecordCyberPolicyEvent_WritesLogWhenEnabled(t *testing.T) {
	repo := &contentModerationTestRepo{}
	svc := NewContentModerationService(
		&contentModerationTestSettingRepo{values: map[string]string{
			SettingKeyRiskControlEnabled: "true",
		}},
		repo,
		nil,
		nil,
		nil,
		nil,
		nil,
		nil, // emailService=nil: email path safely skipped
	)
	t.Cleanup(svc.Stop)

	svc.RecordCyberPolicyEvent(context.Background(), CyberPolicyRecordInput{
		UserID:                 1,
		UserEmail:              "u@x.com",
		Model:                  "gpt-5",
		Endpoint:               "/v1/responses",
		UpstreamMessage:        "flagged prompt echo sk-test-secret",
		UpstreamBody:           `{"error":{"code":"cyber_policy","message":"original cyber prompt sk-test-secret"}}`,
		UpstreamStatus:         400,
		RawInput:               "original cyber prompt sk-test-secret",
		RawInputTruncated:      true,
		RawInputOriginalLength: 99_999,
	})

	logs := repo.snapshotLogs()
	require.Len(t, logs, 1)
	log := logs[0]

	require.Equal(t, "cyber_policy", log.Action)
	require.True(t, log.Flagged)
	require.Equal(t, "cyber_policy", log.HighestCategory)
	require.Contains(t, log.Error, CyberPolicyStoredMessage)
	require.NotContains(t, log.Error, "prompt echo")
	require.NotContains(t, log.Error, "sk-test-secret")
	require.False(t, log.AutoBanned)
	// emailService is nil, so EmailSent must be false
	require.False(t, log.EmailSent)

	// UserID pointer must be set
	require.NotNil(t, log.UserID)
	require.Equal(t, int64(1), *log.UserID)

	// score for cyber_policy is always 1.0
	require.Equal(t, 1.0, log.HighestScore)

	// mode must be post_upstream
	require.Equal(t, "post_upstream", log.Mode)

	// provider
	require.Equal(t, "openai", log.Provider)

	// model
	require.Equal(t, "gpt-5", log.Model)

	// endpoint
	require.Equal(t, "/v1/responses", log.Endpoint)
	require.Equal(t, "original cyber prompt sk-test-secret", log.InputRaw)
	require.True(t, log.InputRawTruncated)
	require.Equal(t, 99_999, log.InputRawOriginalLength)

	// violation count >= 1 (side-effects ran)
	require.GreaterOrEqual(t, log.ViolationCount, 1)

	require.NotContains(t, log.Error, "original cyber prompt")
}

func TestProcessCyberPolicyEvent_ProcessesWithoutAnInMemoryBacklog(t *testing.T) {
	require.ErrorIs(t, (&ContentModerationService{}).ProcessCyberPolicyEvent(context.Background(), CyberPolicyRecordInput{}), ErrCyberPolicyProcessingUnavailable)

	repo := &contentModerationTestRepo{}
	svc := &ContentModerationService{
		settingRepo:    &contentModerationTestSettingRepo{values: map[string]string{SettingKeyRiskControlEnabled: "true"}},
		repo:           repo,
		asyncQueue:     make(chan contentModerationTask, 1),
		cyberDrainDone: make(chan struct{}),
	}
	svc.asyncQueue <- contentModerationTask{}

	require.NoError(t, svc.ProcessCyberPolicyEvent(context.Background(), CyberPolicyRecordInput{
		RequestID: "priority",
		UserID:    1,
		RawInput:  strings.Repeat("x", maxContentModerationAuditInputRunes),
	}))
	require.Len(t, repo.snapshotLogs(), 1)
	require.Len(t, svc.asyncQueue, 1, "cyber processing must not consume or depend on the ordinary moderation FIFO")
	require.Equal(t, int64(1), svc.cyberEnqueued.Load())
	require.Equal(t, int64(1), svc.cyberProcessed.Load())
	require.Zero(t, svc.cyberActive.Load())

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	require.NoError(t, svc.Shutdown(ctx))
	require.ErrorIs(t, svc.ProcessCyberPolicyEvent(context.Background(), CyberPolicyRecordInput{RequestID: "late"}), ErrCyberPolicyProcessingShuttingDown)
}

func TestRecordCyberPolicyEvent_RespectsContentModerationScope(t *testing.T) {
	groupID := int64(7)
	tests := []struct {
		name       string
		config     string
		groupID    *int64
		model      string
		wantCalls  []bool
		wantLogs   int
		wantBanned bool
	}{
		{
			name:     "excluded group",
			config:   `{"all_groups":false,"group_ids":[8],"ban_threshold":1}`,
			groupID:  &groupID,
			model:    "gpt-5",
			wantLogs: 0,
		},
		{
			name:     "ungrouped excluded by selected groups",
			config:   `{"all_groups":false,"group_ids":[7],"ban_threshold":1}`,
			groupID:  nil,
			model:    "gpt-5",
			wantLogs: 0,
		},
		{
			name:     "excluded model",
			config:   `{"all_groups":true,"model_filter":{"type":"include","models":["gpt-4o"]},"ban_threshold":1}`,
			groupID:  &groupID,
			model:    "gpt-5",
			wantLogs: 0,
		},
		{
			name:       "included group and model",
			config:     `{"enabled":false,"mode":"off","sample_rate":0,"all_groups":false,"group_ids":[7],"model_filter":{"type":"include","models":["gpt-5"]},"ban_threshold":1}`,
			groupID:    &groupID,
			model:      "gpt-5",
			wantCalls:  []bool{false},
			wantLogs:   1,
			wantBanned: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := &banCountArgsTestRepo{}
			userRepo := &contentModerationTestUserRepo{user: &User{ID: 1, Role: RoleUser, Status: StatusActive}}
			svc := NewContentModerationService(
				&contentModerationTestSettingRepo{values: map[string]string{
					SettingKeyRiskControlEnabled:      "true",
					SettingKeyContentModerationConfig: tt.config,
				}},
				repo, nil, nil, userRepo, nil, nil, nil,
			)
			t.Cleanup(svc.Stop)

			svc.RecordCyberPolicyEvent(context.Background(), CyberPolicyRecordInput{
				UserID:  1,
				GroupID: tt.groupID,
				Model:   tt.model,
			})

			if tt.wantCalls == nil {
				require.Empty(t, repo.snapshotCountCalls())
			} else {
				require.Equal(t, tt.wantCalls, repo.snapshotCountCalls())
			}
			require.Len(t, repo.snapshotLogs(), tt.wantLogs)
			require.Equal(t, tt.wantBanned, userRepo.user.Status == StatusDisabled)
			if tt.wantBanned {
				require.Len(t, userRepo.updated, 1)
			} else {
				require.Empty(t, userRepo.updated)
			}
		})
	}
}

func TestRecordCyberPolicyEvent_InitialRuntimeSnapshotLoadFailureSkipsEvent(t *testing.T) {
	repo := &banCountArgsTestRepo{}
	settingRepo := &contentModerationRuntimeSettingRepo{values: map[string]string{
		SettingKeyRiskControlEnabled:      "true",
		SettingKeyContentModerationConfig: `{invalid`,
	}}
	svc := NewContentModerationService(settingRepo, repo, nil, nil, nil, nil, nil, nil)
	t.Cleanup(svc.Stop)

	svc.RecordCyberPolicyEvent(context.Background(), CyberPolicyRecordInput{
		UserID: 1,
		Model:  "gpt-5",
	})

	require.Empty(t, repo.snapshotCountCalls())
	require.Empty(t, repo.snapshotLogs())
	getValue, getMultiple := settingRepo.calls()
	require.Zero(t, getValue)
	require.GreaterOrEqual(t, getMultiple, 1)
}

func TestRecordCyberPolicyEvent_RuntimeSnapshotRefreshFailureKeepsStaleScope(t *testing.T) {
	repo := &banCountArgsTestRepo{}
	settingRepo := &contentModerationRuntimeSettingRepo{values: map[string]string{
		SettingKeyRiskControlEnabled:      "true",
		SettingKeyContentModerationConfig: `{"all_groups":true,"model_filter":{"type":"include","models":["gpt-5"]}}`,
	}}
	// Background moderation workers would independently refresh this same fixture.
	svc := &ContentModerationService{settingRepo: settingRepo, repo: repo, runtimeCacheTTL: time.Minute}

	_, err := svc.loadRuntimeSnapshot(context.Background())
	require.NoError(t, err)
	current := svc.runtimeSnapshot.Load()
	require.NotNil(t, current)
	expired := *current
	expired.loadedAt = time.Now().Add(-2 * time.Minute)
	svc.runtimeSnapshot.Store(&expired)
	settingRepo.failMultiple(errors.New("database unavailable"))

	svc.RecordCyberPolicyEvent(context.Background(), CyberPolicyRecordInput{
		UserID: 1,
		Model:  "gpt-5",
	})

	require.Len(t, repo.snapshotLogs(), 1)
	svc.runtimeRefreshMu.Lock()
	svc.runtimeRefreshMu.Unlock()
	getValue, getMultiple := settingRepo.calls()
	require.Zero(t, getValue)
	require.Equal(t, 2, getMultiple)
}

// TestRecordCyberPolicyEvent_CreateLogBeforeEmail verifies F7: the moderation
// log is persisted BEFORE email delivery, and EmailSent is patched afterwards —
// SMTP hangs can no longer swallow the audit record.
//
// Note on email ordering: EmailService is a concrete type with no injectable
// send interface, so SMTP-success cannot be simulated in unit tests.
// With emailService=nil the email block is skipped and UpdateLogEmailSent is not
// called (correct: logPersisted && emailSent guard). The test therefore asserts
// the two invariants that ARE observable without real SMTP:
//  1. CreateLog runs first (calls[0]=="create").
//  2. The log is stored with EmailSent=false (not pre-set to true).
//
// The update_email_sent path is covered by integration/e2e tests where a real
// (or test-double) SMTP endpoint is available.
func TestRecordCyberPolicyEvent_CreateLogBeforeEmail(t *testing.T) {
	repo := &cyberOrderingTestRepo{}
	svc := NewContentModerationService(
		&contentModerationTestSettingRepo{values: map[string]string{
			SettingKeyRiskControlEnabled: "true",
		}},
		repo,
		nil,
		nil,
		nil,
		nil,
		nil,
		nil, // emailService=nil: email path safely skipped; see doc comment above
	)
	t.Cleanup(svc.Stop)

	svc.RecordCyberPolicyEvent(context.Background(), CyberPolicyRecordInput{
		RequestID:       "req-1",
		UserID:          7,
		UserEmail:       "u@example.com",
		Model:           "gpt-5",
		UpstreamMessage: "blocked",
	})

	calls := repo.snapshot()
	require.GreaterOrEqual(t, len(calls), 1, "CreateLog must be called")
	require.Equal(t, "create", calls[0], "CreateLog must run first (F7: log-before-email)")

	// EmailSent must be false when the log is first persisted (new code sets it
	// false before CreateLog; email result is patched via UpdateLogEmailSent).
	emailSents := repo.snapshotEmailSents()
	require.NotEmpty(t, emailSents, "CreateLog must have captured EmailSent value")
	require.False(t, emailSents[0], "log must be stored with EmailSent=false initially (F7)")

	// With emailService=nil, no email is sent, so UpdateLogEmailSent must NOT
	// be called (logPersisted && emailSent guard correctly suppresses the patch).
	require.NotContains(t, calls, "update_email_sent",
		"UpdateLogEmailSent must not be called when no email was sent")
}

// banCountArgsTestRepo 在 contentModerationTestRepo 基础上记录
// CountFlaggedByUserSince 收到的 excludeCyberPolicy 参数，供透传断言。
type banCountArgsTestRepo struct {
	contentModerationTestRepo
	argsMu     sync.Mutex
	countCalls []bool
}

func (r *banCountArgsTestRepo) CountFlaggedByUserSince(ctx context.Context, userID int64, since time.Time, excludeCyberPolicy bool) (int, error) {
	r.argsMu.Lock()
	r.countCalls = append(r.countCalls, excludeCyberPolicy)
	r.argsMu.Unlock()
	return r.contentModerationTestRepo.CountFlaggedByUserSince(ctx, userID, since, excludeCyberPolicy)
}

func (r *banCountArgsTestRepo) snapshotCountCalls() []bool {
	r.argsMu.Lock()
	defer r.argsMu.Unlock()
	out := make([]bool, len(r.countCalls))
	copy(out, r.countCalls)
	return out
}

func TestApplyFlaggedAccountSideEffects_PassesExcludeCyberFlag(t *testing.T) {
	repo := &banCountArgsTestRepo{}
	svc := NewContentModerationService(
		&contentModerationTestSettingRepo{values: map[string]string{}},
		repo, nil, nil, nil, nil, nil, nil,
	)
	t.Cleanup(svc.Stop)
	userID := int64(42)

	cfgExclude := defaultContentModerationConfig()
	cfgExclude.CyberPolicyExcludeFromBanCount = true
	svc.applyFlaggedAccountSideEffects(context.Background(), cfgExclude, &ContentModerationLog{Flagged: true, UserID: &userID})

	cfgDefault := defaultContentModerationConfig() // 默认 false
	svc.applyFlaggedAccountSideEffects(context.Background(), cfgDefault, &ContentModerationLog{Flagged: true, UserID: &userID})

	require.Equal(t, []bool{true, false}, repo.snapshotCountCalls(),
		"applyFlaggedAccountSideEffects 必须把 cfg.CyberPolicyExcludeFromBanCount 透传给 COUNT 查询")
}

func TestRecordCyberPolicyEvent_ExcludeFromBanCount_SkipsBanJudgment(t *testing.T) {
	repo := &banCountArgsTestRepo{}
	svc := NewContentModerationService(
		&contentModerationTestSettingRepo{values: map[string]string{
			SettingKeyRiskControlEnabled:      "true",
			SettingKeyContentModerationConfig: `{"cyber_policy_exclude_from_ban_count":true}`,
		}},
		repo, nil, nil, nil, nil, nil, nil,
	)
	t.Cleanup(svc.Stop)

	svc.RecordCyberPolicyEvent(context.Background(), CyberPolicyRecordInput{
		UserID:          1,
		UserEmail:       "u@x.com",
		Model:           "gpt-5",
		Endpoint:        "/v1/responses",
		UpstreamMessage: "flagged",
		UpstreamStatus:  400,
	})

	require.Empty(t, repo.snapshotCountCalls(), "开关开时不得执行封号计数查询")
	logs := repo.snapshotLogs()
	require.Len(t, logs, 1, "风控日志必须照记")
	require.True(t, logs[0].Flagged, "日志仍标记 Flagged=true（列表可见可筛）")
	require.Equal(t, "cyber_policy", logs[0].Action)
	require.Equal(t, 0, logs[0].ViolationCount, "不参与计数时 ViolationCount 保持 0")
	require.False(t, logs[0].AutoBanned)
}

func TestRecordCyberPolicyEvent_DefaultCountsTowardBan(t *testing.T) {
	repo := &banCountArgsTestRepo{}
	svc := NewContentModerationService(
		&contentModerationTestSettingRepo{values: map[string]string{
			SettingKeyRiskControlEnabled: "true",
		}},
		repo, nil, nil, nil, nil, nil, nil,
	)
	t.Cleanup(svc.Stop)

	svc.RecordCyberPolicyEvent(context.Background(), CyberPolicyRecordInput{
		UserID:          1,
		UserEmail:       "u@x.com",
		Model:           "gpt-5",
		Endpoint:        "/v1/responses",
		UpstreamMessage: "flagged",
		UpstreamStatus:  400,
	})

	require.Equal(t, []bool{false}, repo.snapshotCountCalls(),
		"默认配置必须执行计数查询且不排除 cyber 行")
	logs := repo.snapshotLogs()
	require.Len(t, logs, 1)
	require.GreaterOrEqual(t, logs[0].ViolationCount, 1, "默认路径行为不变（现状回归）")
}

type blockingCyberRepo struct {
	contentModerationTestRepo
	started chan struct{}
	release chan struct{}
}

func (r *blockingCyberRepo) CreateLog(ctx context.Context, log *ContentModerationLog) error {
	select {
	case r.started <- struct{}{}:
	default:
	}
	select {
	case <-r.release:
		return r.contentModerationTestRepo.CreateLog(ctx, log)
	case <-ctx.Done():
		return ctx.Err()
	}
}

type failingCyberRepo struct {
	contentModerationTestRepo
	err error
}

func (r *failingCyberRepo) CreateLog(ctx context.Context, log *ContentModerationLog) error {
	return r.err
}

type concurrentCyberRepo struct {
	contentModerationTestRepo
	countDelay time.Duration
}

func (r *concurrentCyberRepo) CountFlaggedByUserSince(ctx context.Context, userID int64, since time.Time, excludeCyberPolicy bool) (int, error) {
	r.mu.Lock()
	count := 0
	for _, log := range r.logs {
		if log.UserID == nil || *log.UserID != userID || !log.Flagged || log.Action == ContentModerationActionHashBlock {
			continue
		}
		if excludeCyberPolicy && log.Action == ContentModerationActionCyberPolicy {
			continue
		}
		if log.CreatedAt.IsZero() || log.CreatedAt.Before(since) {
			continue
		}
		count++
	}
	r.mu.Unlock()
	if r.countDelay > 0 {
		time.Sleep(r.countDelay)
	}
	return count, nil
}

type concurrentCyberUserRepo struct {
	contentModerationTestUserRepo
	mu sync.Mutex
}

func (r *concurrentCyberUserRepo) GetByID(ctx context.Context, id int64) (*User, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.user == nil {
		return nil, ErrUserNotFound
	}
	clone := *r.user
	return &clone, nil
}

func (r *concurrentCyberUserRepo) Update(ctx context.Context, user *User, fields UserUpdateFields) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if user == nil {
		return nil
	}
	clone := *user
	r.updated = append(r.updated, clone)
	r.user = &clone
	return nil
}

func (r *concurrentCyberUserRepo) snapshot() (*User, int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.user == nil {
		return nil, len(r.updated)
	}
	clone := *r.user
	return &clone, len(r.updated)
}

func TestContentModerationShutdown_WaitsForActiveCyberEventAndRejectsNewOnes(t *testing.T) {
	repo := &blockingCyberRepo{
		started: make(chan struct{}, 1),
		release: make(chan struct{}),
	}
	svc := NewContentModerationService(
		&contentModerationTestSettingRepo{values: map[string]string{SettingKeyRiskControlEnabled: "true"}},
		repo, nil, nil, nil, nil, nil, nil,
	)

	var afterProcessed atomic.Int64
	processDone := make(chan error, 1)
	go func() {
		processDone <- svc.ProcessCyberPolicyEvent(context.Background(), CyberPolicyRecordInput{
			RequestID: "req-active",
			UserID:    1,
			AfterProcess: func(context.Context) error {
				afterProcessed.Add(1)
				return nil
			},
		})
	}()
	select {
	case <-repo.started:
	case <-time.After(time.Second):
		t.Fatal("cyber processing did not start")
	}

	drainCtx, drainCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer drainCancel()
	shutdownDone := make(chan error, 1)
	go func() { shutdownDone <- svc.Shutdown(drainCtx) }()
	require.Eventually(t, func() bool {
		svc.cyberAcceptMu.RLock()
		defer svc.cyberAcceptMu.RUnlock()
		return svc.cyberClosed
	}, time.Second, time.Millisecond)
	require.ErrorIs(t, svc.ProcessCyberPolicyEvent(context.Background(), CyberPolicyRecordInput{RequestID: "late"}), ErrCyberPolicyProcessingShuttingDown)
	close(repo.release)
	require.NoError(t, <-processDone)
	require.NoError(t, <-shutdownDone)
	require.Len(t, repo.snapshotLogs(), 1)
	require.Equal(t, int64(1), svc.cyberProcessed.Load())
	require.Equal(t, int64(1), afterProcessed.Load())
	require.Equal(t, int64(1), svc.cyberDropped.Load())
}

func TestRecordCyberPolicyEvent_RunsAfterProcessWhenPersistenceFails(t *testing.T) {
	repoErr := errors.New("audit database unavailable")
	afterErr := errors.New("accounting unavailable")
	repo := &failingCyberRepo{err: repoErr}
	svc := NewContentModerationService(
		&contentModerationTestSettingRepo{values: map[string]string{SettingKeyRiskControlEnabled: "true"}},
		repo, nil, nil, nil, nil, nil, nil,
	)
	var called atomic.Int64

	err := svc.RecordCyberPolicyEvent(context.Background(), CyberPolicyRecordInput{
		RequestID: "req-independent-side-effects",
		UserID:    1,
		AfterProcess: func(context.Context) error {
			called.Add(1)
			return afterErr
		},
	})

	require.ErrorIs(t, err, repoErr)
	require.ErrorIs(t, err, afterErr)
	require.Equal(t, int64(1), called.Load())
	require.NoError(t, svc.Shutdown(context.Background()))
}

func TestContentModerationShutdown_DeadlineCancelsActiveProcessingBeforeReturn(t *testing.T) {
	repo := &blockingCyberRepo{
		started: make(chan struct{}, 1),
		release: make(chan struct{}),
	}
	svc := NewContentModerationService(
		&contentModerationTestSettingRepo{values: map[string]string{SettingKeyRiskControlEnabled: "true"}},
		repo, nil, nil, nil, nil, nil, nil,
	)

	processDone := make(chan error, 1)
	go func() {
		processDone <- svc.ProcessCyberPolicyEvent(context.Background(), CyberPolicyRecordInput{RequestID: "req-active", UserID: 1})
	}()
	select {
	case <-repo.started:
	case <-time.After(time.Second):
		t.Fatal("cyber processing did not start")
	}

	shortCtx, shortCancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer shortCancel()
	require.ErrorIs(t, svc.Shutdown(shortCtx), context.DeadlineExceeded)
	require.Error(t, <-processDone)
	require.ErrorIs(t, svc.ProcessCyberPolicyEvent(context.Background(), CyberPolicyRecordInput{RequestID: "late"}), ErrCyberPolicyProcessingShuttingDown, "shutdown must atomically stop admission")
	require.Empty(t, repo.snapshotLogs())
	require.Zero(t, svc.cyberActive.Load())
	require.Equal(t, int64(1), svc.cyberErrors.Load(), "the active operation must expose cancellation")
	require.Zero(t, svc.cyberProcessed.Load())
	require.Equal(t, int64(1), svc.cyberDropped.Load())

	close(repo.release)
	require.Empty(t, repo.snapshotLogs(), "Shutdown must not leave processing touching persistence after it returns")
	require.NoError(t, svc.Shutdown(context.Background()), "repeated shutdown observes the already-stopped service")
}

func TestProcessCyberPolicyEvent_ObservesPersistenceFailure(t *testing.T) {
	repo := &failingCyberRepo{err: errors.New("database unavailable")}
	svc := NewContentModerationService(
		&contentModerationTestSettingRepo{values: map[string]string{SettingKeyRiskControlEnabled: "true"}},
		repo, nil, nil, nil, nil, nil, nil,
	)
	require.Error(t, svc.ProcessCyberPolicyEvent(context.Background(), CyberPolicyRecordInput{RequestID: "req-db-failure", UserID: 1}))

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	require.NoError(t, svc.Shutdown(ctx))
	require.Equal(t, int64(1), svc.cyberEnqueued.Load())
	require.Equal(t, int64(1), svc.cyberErrors.Load())
	require.Zero(t, svc.cyberProcessed.Load())
}

func TestRecordCyberPolicyEvent_ConcurrentSameUserCountsAndBansAtThreshold(t *testing.T) {
	testConcurrentPolicyEvents(t, false)
}

func TestRecordOpenAISafetyEvent_SharesConcurrentUserThreshold(t *testing.T) {
	testConcurrentPolicyEvents(t, true)
}

func testConcurrentPolicyEvents(t *testing.T, mixOpenAI bool) {
	t.Helper()
	const (
		userID     = int64(4242)
		eventCount = 16
		threshold  = 10
	)
	repo := &concurrentCyberRepo{countDelay: 5 * time.Millisecond}
	userRepo := &concurrentCyberUserRepo{contentModerationTestUserRepo: contentModerationTestUserRepo{
		user: &User{ID: userID, Role: RoleUser, Status: StatusActive},
	}}
	svc := NewContentModerationService(
		&contentModerationTestSettingRepo{values: map[string]string{
			SettingKeyRiskControlEnabled:      "true",
			SettingKeyContentModerationConfig: `{"auto_ban_enabled":true,"ban_threshold":10,"violation_window_hours":24}`,
		}},
		repo, nil, nil, userRepo, nil, nil, nil,
	)

	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(eventCount)
	for i := 0; i < eventCount; i++ {
		go func(index int) {
			defer wg.Done()
			<-start
			if mixOpenAI && index%2 == 0 {
				svc.RecordOpenAISafetyEvent(context.Background(), OpenAISafetyRecordInput{
					RequestID: fmt.Sprintf("concurrent-%d", index),
					UserID:    userID,
					Model:     "gpt-5",
					Endpoint:  "/v1/responses",
				})
				return
			}
			svc.RecordCyberPolicyEvent(context.Background(), CyberPolicyRecordInput{
				RequestID: fmt.Sprintf("concurrent-%d", index),
				UserID:    userID,
			})
		}(i)
	}
	close(start)
	wg.Wait()

	logs := repo.snapshotLogs()
	require.Len(t, logs, eventCount)
	counts := make(map[int]int, eventCount)
	autoBannedAtThreshold := false
	for _, log := range logs {
		counts[log.ViolationCount]++
		if log.ViolationCount == threshold && log.AutoBanned {
			autoBannedAtThreshold = true
		}
	}
	for count := 1; count <= eventCount; count++ {
		require.Equalf(t, 1, counts[count], "violation count %d must be assigned exactly once", count)
	}
	require.True(t, autoBannedAtThreshold, "the event reaching the threshold must carry the ban result")
	user, updates := userRepo.snapshot()
	require.NotNil(t, user)
	require.Equal(t, StatusDisabled, user.Status)
	require.Equal(t, 1, updates, "the user must be disabled exactly once")
}

func TestContentModerationUserLockHonorsContextWhileWaiting(t *testing.T) {
	svc := NewContentModerationService(nil, &contentModerationTestRepo{}, nil, nil, nil, nil, nil, nil)
	const userID int64 = 19
	lock := svc.moderationUserLocks[uint64(userID)%uint64(len(svc.moderationUserLocks))]
	lock <- struct{}{}
	defer func() { <-lock }()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	err := svc.withContentModerationUserLock(ctx, userID, func(context.Context) error {
		t.Fatal("callback must not run after lock timeout")
		return nil
	})
	require.ErrorIs(t, err, context.DeadlineExceeded)
}

func TestContentModerationUserLockIsSharedByCyberAndOrdinaryFlaggedWrites(t *testing.T) {
	repo := &contentModerationTestRepo{}
	svc := NewContentModerationService(
		&contentModerationTestSettingRepo{values: map[string]string{SettingKeyRiskControlEnabled: "true"}},
		repo, nil, nil, nil, nil, nil, nil,
	)
	const userID int64 = 23
	lock := svc.moderationUserLocks[uint64(userID)%uint64(len(svc.moderationUserLocks))]
	lock <- struct{}{}

	cyberDone := make(chan error, 1)
	go func() {
		cyberDone <- svc.RecordCyberPolicyEvent(context.Background(), CyberPolicyRecordInput{UserID: userID, Model: "gpt-5"})
	}()
	ordinaryDone := make(chan struct{})
	go func() {
		uid := userID
		svc.persistContentModerationLog(context.Background(), defaultContentModerationConfig(), &ContentModerationLog{
			UserID:   &uid,
			Flagged:  true,
			Action:   ContentModerationActionBlock,
			Endpoint: "/v1/responses",
		}, "", false, true)
		close(ordinaryDone)
	}()

	select {
	case err := <-cyberDone:
		t.Fatalf("cyber write bypassed the shared user lock: %v", err)
	case <-ordinaryDone:
		t.Fatal("ordinary write bypassed the shared user lock")
	case <-time.After(20 * time.Millisecond):
	}
	<-lock

	require.NoError(t, <-cyberDone)
	select {
	case <-ordinaryDone:
	case <-time.After(time.Second):
		t.Fatal("ordinary write did not complete after the shared lock was released")
	}
	require.Len(t, repo.snapshotLogs(), 2)
}
