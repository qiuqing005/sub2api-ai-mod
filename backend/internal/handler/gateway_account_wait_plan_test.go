//go:build unit

package handler

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

type accountPlanCache struct {
	fakeConcurrencyCache
	allow, ready                bool
	queueErr, slotErr           error
	onWait                      func()
	accountID                   int64
	limit, entered, left, freed int
}

func (q *accountPlanCache) AcquireAccountSlot(context.Context, int64, int, string) (bool, error) {
	if q.entered != 0 {
		return q.slotErr == nil, q.slotErr
	}
	return q.ready, nil
}

func (q *accountPlanCache) ReleaseAccountSlot(context.Context, int64, string) error {
	q.freed++
	return nil
}

func (q *accountPlanCache) IncrementAccountWaitCount(_ context.Context, accountID int64, maxWaiting int) (bool, error) {
	q.accountID, q.limit = accountID, maxWaiting
	if q.onWait != nil {
		q.onWait()
	}
	if q.allow && q.queueErr == nil {
		q.entered++
	}
	return q.allow, q.queueErr
}

func (q *accountPlanCache) DecrementAccountWaitCount(ctx context.Context, id int64) error {
	if ctx.Err() == nil && id == q.accountID {
		q.left++
	}
	return nil
}

func TestGatewayAccountWaitPlanExit(t *testing.T) {
	for _, tc := range []struct {
		name            string
		status, entered int
	}{
		{"immediate", 200, 0}, {"full", 429, 0}, {"zero", 429, 0}, {"queue-error", 503, 0},
		{"canceled", 499, 1}, {"timeout", 429, 1}, {"slot-error", 503, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequestWithContext(ctx, "POST", "/", nil)
			q := &accountPlanCache{allow: tc.name != "full", ready: tc.name == "immediate"}
			plan := &service.AccountWaitPlan{AccountID: 41, MaxConcurrency: 2, MaxWaiting: 3, Timeout: time.Second}
			switch tc.name {
			case "zero":
				plan.MaxWaiting = 0
			case "canceled":
				q.onWait = cancel
			case "timeout":
				plan.Timeout = time.Millisecond
			case "queue-error":
				q.queueErr = errors.New("queue unavailable")
			case "slot-error":
				q.slotErr = errors.New("slot unavailable")
			}
			helper := NewConcurrencyHelper(service.NewConcurrencyService(q), SSEPingFormatClaude, 0)
			release, err := helper.acquireAccountSlotWithPlan(c, 41, plan, false, nil)
			if tc.status == 200 {
				require.NoError(t, err)
				release()
				require.Equal(t, 1, q.freed)
			} else {
				require.Nil(t, release)
				status, _, _, _ := concurrencyErrorResponse(err, "account")
				require.Equal(t, tc.status, status)
			}
			require.Equal(t, tc.entered, q.entered)
			require.Equal(t, tc.entered, q.left)
		})
	}
}

func TestGatewayAccountWaitSessionOwnership(t *testing.T) {
	for _, path := range []string{"/v1/chat/completions", "/v1/responses"} {
		for _, race := range []string{"sole", "existing", "reused-while-waiting"} {
			t.Run(path+"/"+race, func(t *testing.T) {
				ctx := context.Background()
				server := miniredis.RunT(t)
				rdb := redis.NewClient(&redis.Options{Addr: server.Addr()})
				defer rdb.Close()
				sessions := repository.NewSessionLimitCache(rdb, 5)
				group := &service.Group{ID: 42, Platform: service.PlatformAnthropic, Status: service.StatusActive, Hydrated: true}
				account := &service.Account{ID: 93, Platform: group.Platform, Type: service.AccountTypeOAuth, GroupIDs: []int64{group.ID},
					Status: service.StatusActive, Schedulable: true, Concurrency: 1, Extra: map[string]any{"max_sessions": 1}}
				cfg := &config.Config{RunMode: config.RunModeSimple}
				cfg.Gateway.Scheduling.FallbackMaxWaiting = 1
				cfg.Gateway.Scheduling.FallbackWaitTimeout = time.Second
				q := &accountPlanCache{}
				slots := service.NewConcurrencyService(q)
				snap := service.NewSchedulerSnapshotService(&fakeSchedulerCache{accounts: []*service.Account{account}}, nil, nil, nil, nil)
				gw := service.NewGatewayService(nil, &fakeGroupRepo{group: group}, nil, nil, nil, nil, nil, nil, cfg, snap, slots,
					service.NewBillingService(cfg, nil), nil, nil, nil, nil, nil, nil, sessions, nil, nil, nil, nil, nil, nil, nil, nil, nil)
				billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
				t.Cleanup(billing.Stop)
				h := &GatewayHandler{gatewayService: gw, cfg: cfg, billingCacheService: billing,
					concurrencyHelper: NewConcurrencyHelper(slots, SSEPingFormatClaude, 0)}
				env := &cachedBillingEnv{h: h, group: group, apiKey: &service.APIKey{ID: 7, GroupID: &group.ID, Group: group,
					UserID: 3, User: &service.User{ID: 3, Concurrency: 10}}}
				body, call := `{"model":"claude-sonnet-4-5","input":"hi"}`, h.Responses
				if path == "/v1/chat/completions" {
					body, call = `{"model":"claude-sonnet-4-5","messages":[{"role":"user","content":"hi"}]}`, h.ChatCompletions
				}
				// Hold a real acquired selection across the other request's queue rejection.
				acquire := func(session string) {
					q.ready = true
					defer func() { q.ready = false }()
					held, err := gw.SelectAccountWithLoadAwareness(ctx, &group.ID, session, "claude-sonnet-4-5", nil, "", 0)
					require.NoError(t, err)
					require.True(t, held.Acquired)
					t.Cleanup(held.ReleaseFunc)
				}
				var session string
				q.onWait = func() {
					members, err := rdb.ZRange(ctx, "session_limit:account:93", 0, -1).Result()
					require.NoError(t, err)
					require.Len(t, members, 1)
					session = members[0]
					if race == "reused-while-waiting" {
						acquire(session)
					}
				}
				if race == "existing" {
					// Discover the handler's session key, then occupy it before retry.
					require.Equal(t, http.StatusTooManyRequests, env.serve("POST", path, body, nil, call).Code)
					require.NotEmpty(t, session)
					acquire(session)
				}
				r := env.serve("POST", path, body, nil, call)
				require.Equal(t, http.StatusTooManyRequests, r.Code, r.Body.String())
				require.Contains(t, r.Body.String(), gatewayQueueFullCode)
				require.NotEmpty(t, session)
				allowed, err := sessions.RegisterSession(ctx, account.ID, "different", 1, time.Minute)
				require.NoError(t, err)
				require.Equal(t, race == "sole", allowed)
			})
		}
	}
}

func TestClaudeCodeOnlyFallback_AccountWaitPlanAndBilling(t *testing.T) {
	for _, path := range []string{"/v1/responses", "/v1/chat/completions"} {
		for _, outcome := range []string{"full", "admitted"} {
			t.Run(path+"/"+outcome, func(t *testing.T) {
				primary := &service.Group{ID: 91, Platform: service.PlatformAnthropic, Status: service.StatusActive, Hydrated: true, ClaudeCodeOnly: true}
				fallback := &service.Group{ID: 92, Platform: service.PlatformAnthropic, Status: service.StatusActive, Hydrated: true}
				primary.FallbackGroupID = &fallback.ID
				account := &service.Account{
					ID: 93, Platform: service.PlatformAnthropic, Type: service.AccountTypeAPIKey,
					Status: service.StatusActive, Schedulable: true, Concurrency: 2, GroupIDs: []int64{fallback.ID},
					Credentials: map[string]any{"api_key": "fixture", "base_url": "https://example.invalid"},
				}
				cfg := &config.Config{RunMode: config.RunModeSimple}
				cfg.Gateway.Scheduling.FallbackMaxWaiting = 7
				cfg.Gateway.Scheduling.FallbackWaitTimeout = time.Second
				q := &accountPlanCache{allow: outcome == "admitted"}
				slots := service.NewConcurrencyService(q)
				sticky := &stickyWritebackCache{finished: true}
				groups := &multiGroupStubRepo{byID: map[int64]*service.Group{primary.ID: primary, fallback.ID: fallback}}
				snap := service.NewSchedulerSnapshotService(&platformScopedSchedulerCache{fakeSchedulerCache{accounts: []*service.Account{account}}}, nil, nil, nil, nil)
				logs := &compositePoolUsageLogRepo{}
				up := &compositePoolFakeUpstream{respond: func(_ compositePoolUpstreamCall, _ int) *http.Response {
					require.Equal(t, 1, q.left)
					require.Zero(t, q.freed)
					return anthropicMessagesSSEStreamResponse()
				}}
				gw := service.NewGatewayService(nil, groups, logs, nil, nil, nil, nil, sticky, cfg, snap, slots,
					service.NewBillingService(cfg, nil), nil, nil, nil, up, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
				billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
				t.Cleanup(billing.Stop)
				h := &GatewayHandler{gatewayService: gw, cfg: cfg, billingCacheService: billing,
					concurrencyHelper: NewConcurrencyHelper(slots, SSEPingFormatClaude, 0), maxAccountSwitches: 2}
				body := `{"model":"claude-sonnet-4-5","input":"hi"}`
				if path == "/v1/chat/completions" {
					body = `{"model":"claude-sonnet-4-5","messages":[{"role":"user","content":"hi"}]}`
				}
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequestWithContext(context.WithValue(context.Background(), ctxkey.Group, primary), "POST", path, strings.NewReader(body))
				c.Request.Header.Set("Content-Type", "application/json")
				key := &service.APIKey{ID: 1, UserID: 1, GroupID: &primary.ID, Group: primary, User: &service.User{ID: 1, Concurrency: 4}}
				c.Set(string(middleware.ContextKeyAPIKey), key)
				c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 1, Concurrency: 4})
				if path == "/v1/responses" {
					h.Responses(c)
				} else {
					h.ChatCompletions(c)
				}
				require.Equal(t, account.ID, q.accountID, rec.Body.String())
				require.Equal(t, 7, q.limit)
				require.Equal(t, q.entered, q.left)
				if !q.allow {
					require.Equal(t, http.StatusTooManyRequests, rec.Code)
					require.Contains(t, rec.Body.String(), gatewayQueueFullCode)
					require.Zero(t, q.left)
					require.Zero(t, q.freed)
					require.Empty(t, up.calls)
					require.Empty(t, logs.snapshot())
					return
				}
				require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
				require.Equal(t, 1, q.freed)
				require.NotEmpty(t, sticky.calls)
				for _, call := range sticky.calls {
					require.Equal(t, fallback.ID, call.groupID)
				}
				require.Len(t, logs.snapshot(), 1)
				require.Equal(t, &primary.ID, logs.snapshot()[0].GroupID)
			})
		}
	}
}
