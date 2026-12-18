//go:build unit

package handler

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	pkghttputil "github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	middleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

// releaseCountingConcurrencyCache 统计用户/账号名额的释放次数。
type releaseCountingConcurrencyCache struct {
	fakeConcurrencyCache
	userReleases    atomic.Int32
	accountReleases atomic.Int32
}

func (c *releaseCountingConcurrencyCache) ReleaseUserSlot(context.Context, int64, string) error {
	c.userReleases.Add(1)
	return nil
}

func (c *releaseCountingConcurrencyCache) ReleaseAccountSlot(context.Context, int64, string) error {
	c.accountReleases.Add(1)
	return nil
}

// blockingMessagesUpstream 收到请求后阻塞：放行时返回带用量的非流式响应（failStatus>0
// 时改为返回该错误状态码）；请求 context 被取消时返回错误（与真实 transport 一致）。
type blockingMessagesUpstream struct {
	service.HTTPUpstream
	failStatus   int
	bufferedSSE  bool
	bodyWaiting  chan struct{}
	bodyPrefix   string
	received     chan struct{}
	release      chan struct{}
	canceled     atomic.Bool
	calls        atomic.Int32
	receivedOnce sync.Once
}

const drainMessagesResponse = `{"id":"msg_drain","type":"message","role":"assistant","model":"claude-sonnet-4.5","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":321,"output_tokens":45}}`

func (u *blockingMessagesUpstream) DoWithTLS(req *http.Request, _ string, _ int64, _ int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	ctx, release := pkghttputil.NewUpstreamAttemptContext(req.Context(), time.Hour)
	u.calls.Add(1)
	u.receivedOnce.Do(func() { close(u.received) })
	if u.bodyWaiting != nil {
		resp := anthropicMessagesSSEStreamResponse()
		tail := &drainWaitingReader{ctx: ctx, upstream: u}
		resp.Body = &drainMessagesBody{Reader: io.MultiReader(strings.NewReader(u.bodyPrefix), tail), release: release}
		return resp, nil
	}
	select {
	case <-u.release:
		body := func(data string) io.ReadCloser {
			return &drainMessagesBody{Reader: strings.NewReader(data), release: release}
		}
		if u.failStatus > 0 {
			return &http.Response{
				StatusCode: u.failStatus,
				Header:     http.Header{"Content-Type": []string{"application/json"}, "x-request-id": []string{"rid-msg-drain-err"}},
				Body:       body(`{"type":"error","error":{"type":"api_error","message":"bad gateway"}}`),
			}, nil
		}
		if u.bufferedSSE {
			resp := anthropicMessagesSSEStreamResponse()
			resp.Body = &drainMessagesBody{Reader: resp.Body, release: release}
			return resp, nil
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}, "x-request-id": []string{"rid-msg-drain"}},
			Body:       body(drainMessagesResponse),
		}, nil
	case <-ctx.Done():
		release()
		u.canceled.Store(true)
		return nil, errors.New("upstream request canceled: " + ctx.Err().Error())
	}
}

type drainWaitingReader struct {
	ctx      context.Context
	upstream *blockingMessagesUpstream
}

func (r *drainWaitingReader) Read([]byte) (int, error) {
	close(r.upstream.bodyWaiting)
	select {
	case <-r.ctx.Done():
		r.upstream.canceled.Store(true)
		return 0, r.ctx.Err()
	case <-r.upstream.release:
		return 0, io.EOF
	}
}

type drainMessagesBody struct {
	io.Reader
	release context.CancelFunc
}

func (b *drainMessagesBody) Close() error {
	b.release()
	return nil
}

type drainMessagesHarness struct {
	handler     *GatewayHandler
	upstream    *blockingMessagesUpstream
	usageRepo   *compositePoolUsageLogRepo
	concurrency *releaseCountingConcurrencyCache
	apiKey      *service.APIKey
	logs        *observer.ObservedLogs
	logger      *zap.Logger
}

type drainHarnessOptions struct {
	timeoutSeconds int
	passthrough    bool // true：账号开 anthropic_passthrough；false：走 gateway_forward 的常规非流式路径
	failStatus     int  // >0：上游放行后返回该错误状态码
}

func newDrainMessagesHarness(t *testing.T, timeoutSeconds int) *drainMessagesHarness {
	return newDrainMessagesHarnessWith(t, drainHarnessOptions{timeoutSeconds: timeoutSeconds, passthrough: true})
}

func newDrainMessagesHarnessWith(t *testing.T, opts drainHarnessOptions) *drainMessagesHarness {
	t.Helper()
	gin.SetMode(gin.TestMode)
	groupID := int64(9700)
	group := &service.Group{
		ID: groupID, Hydrated: true, Platform: service.PlatformAnthropic, Status: service.StatusActive,
		RateMultiplier: 1, SubscriptionType: service.SubscriptionTypeStandard,
	}
	rate := 1.0
	extra := map[string]any{}
	if opts.passthrough {
		extra["anthropic_passthrough"] = true
	}
	account := &service.Account{
		ID: 9701, Name: "drain-acct", Platform: service.PlatformAnthropic, Type: service.AccountTypeAPIKey,
		Status: service.StatusActive, Schedulable: true, Concurrency: 1, RateMultiplier: &rate,
		Credentials:   map[string]any{"api_key": "test-key"},
		Extra:         extra,
		AccountGroups: []service.AccountGroup{{AccountID: 9701, GroupID: groupID}},
	}
	cfg := &config.Config{RunMode: config.RunModeSimple}
	cfg.Security = config.SecurityConfig{URLAllowlist: config.URLAllowlistConfig{Enabled: false}}
	cfg.Gateway.NonStreamClientDisconnectTimeout = opts.timeoutSeconds

	upstream := &blockingMessagesUpstream{failStatus: opts.failStatus, received: make(chan struct{}), release: make(chan struct{})}
	usageRepo := &compositePoolUsageLogRepo{}
	concurrency := &releaseCountingConcurrencyCache{}
	concurrencyService := service.NewConcurrencyService(concurrency)
	snapshot := service.NewSchedulerSnapshotService(&fakeSchedulerCache{accounts: []*service.Account{account}}, nil, nil, nil, nil)
	gw := service.NewGatewayService(
		nil, &fakeGroupRepo{group: group}, usageRepo, nil, nil, nil, nil, nil, cfg,
		snapshot, concurrencyService, service.NewBillingService(cfg, nil), nil, nil, nil, upstream,
		service.NewDeferredService(nil, nil, 0), nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil,
	)
	billingCache := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billingCache.Stop)
	h := &GatewayHandler{
		gatewayService: gw, billingCacheService: billingCache, cfg: cfg, maxAccountSwitches: 3,
		concurrencyHelper: NewConcurrencyHelper(concurrencyService, SSEPingFormatClaude, 0),
	}
	apiKey := &service.APIKey{ID: 9702, UserID: 9703, GroupID: &groupID, Group: group, User: &service.User{ID: 9703, Balance: 100, Concurrency: 5}}
	core, logs := observer.New(zapcore.InfoLevel)
	return &drainMessagesHarness{handler: h, upstream: upstream, usageRepo: usageRepo, concurrency: concurrency, apiKey: apiKey, logs: logs, logger: zap.New(core)}
}

func (hs *drainMessagesHarness) serve(ctx context.Context) <-chan struct{} {
	return hs.serveEndpoint(ctx, EndpointMessages,
		`{"model":"claude-sonnet-4.5","max_tokens":16,"stream":false,"messages":[{"role":"user","content":"drain test"}]}`, hs.handler.Messages)
}

func (hs *drainMessagesHarness) serveEndpoint(ctx context.Context, endpoint, body string, forward gin.HandlerFunc) <-chan struct{} {
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, endpoint, strings.NewReader(body)).WithContext(logger.IntoContext(ctx, hs.logger))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Set(string(middleware.ContextKeyAPIKey), hs.apiKey)
	c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 9703, Concurrency: 5})
	done := make(chan struct{})
	go func() {
		defer close(done)
		forward(c)
	}()
	return done
}

func TestGatewayNonStreamDrainBeforeBufferedHeaders(t *testing.T) {
	for _, endpoint := range []string{EndpointResponses, EndpointChatCompletions} {
		t.Run(endpoint, func(t *testing.T) {
			hs := newDrainMessagesHarnessWith(t, drainHarnessOptions{timeoutSeconds: 30})
			hs.upstream.bufferedSSE = true
			body, forward := poolResponsesBody(), hs.handler.Responses
			if endpoint == EndpointChatCompletions {
				body, forward = poolChatCompletionsBody(), hs.handler.ChatCompletions
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			want := service.NonStreamDrainStats()
			done := hs.serveEndpoint(ctx, endpoint, strings.Replace(body, "my-model", "claude-sonnet-4.5", 1), forward)
			hs.disconnectAndHold(t, cancel)
			hs.releaseAndWait(t, done)
			want.Completed++
			require.Equal(t, want, service.NonStreamDrainStats())
			require.EqualValues(t, 1, hs.upstream.calls.Load())
			require.EqualValues(t, 1, hs.concurrency.userReleases.Load())
			require.EqualValues(t, 1, hs.concurrency.accountReleases.Load())
			usage := hs.usageRepo.snapshot()
			require.Len(t, usage, 1)
			require.Equal(t, 12, usage[0].InputTokens)
			require.Equal(t, 5, usage[0].OutputTokens)
		})
	}
}

func TestGatewayNonStreamDrainBufferedCancellation(t *testing.T) {
	for _, endpoint := range []string{EndpointResponses, EndpointChatCompletions} {
		for _, tc := range []struct {
			name                           string
			timeout                        int
			beforeHeaders, partial, reject bool
		}{
			{name: "disabled_before_headers", beforeHeaders: true},
			{name: "disabled_during_body"},
			{name: "disabled_partial_usage", partial: true},
			{name: "timeout_no_usage", timeout: 1},
			{name: "timeout_partial_usage", timeout: 1, partial: true},
			{name: "limit_no_usage", timeout: 30, reject: true},
			{name: "limit_partial_usage", timeout: 30, reject: true, partial: true},
		} {
			t.Run(endpoint+"/"+tc.name, func(t *testing.T) {
				hs := newDrainMessagesHarnessWith(t, drainHarnessOptions{timeoutSeconds: tc.timeout})
				if tc.reject {
					other, leave := context.WithCancel(context.Background())
					_, held := service.WithNonStreamDisconnectDrain(other, time.Minute)
					defer held.Stop()
					leave()
					require.True(t, held.Begin())
					hs.handler.settingService = service.NewSettingService(&oauthCaptchaSettingRepo{values: map[string]string{
						"non_stream_drain_settings": `{"timeout_seconds":30,"max_concurrent":1}`,
					}}, hs.handler.cfg)
					_, err := hs.handler.settingService.GetAllSettings(context.Background())
					require.NoError(t, err)
				}
				waiting := hs.upstream.received
				if !tc.beforeHeaders {
					hs.upstream.bodyWaiting = make(chan struct{})
					waiting = hs.upstream.bodyWaiting
				}
				if tc.partial {
					hs.upstream.bodyPrefix = "event: message_start\ndata: " +
						`{"type":"message_start","message":{"id":"msg_partial","type":"message","role":"assistant","content":[],"usage":{"input_tokens":17}}}` + "\n\n"
				}
				body, forward := poolResponsesBody(), hs.handler.Responses
				if endpoint == EndpointChatCompletions {
					body, forward = poolChatCompletionsBody(), hs.handler.ChatCompletions
				}
				want := service.NonStreamDrainStats()
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				done := hs.serveEndpoint(ctx, endpoint, strings.Replace(body, "my-model", "claude-sonnet-4.5", 1), forward)
				defer hs.releaseAndWait(t, done)
				select {
				case <-waiting:
				case <-time.After(5 * time.Second):
					t.Fatal("buffered request never reached the target phase")
				}
				cancel()
				select {
				case <-done:
				case <-time.After(3 * time.Second):
					t.Fatal("buffered upstream outlived its drain policy")
				}
				switch {
				case tc.reject:
					want.Rejected++
				case tc.timeout > 0:
					want.TimedOut++
				}
				require.Equal(t, want, service.NonStreamDrainStats())
				require.True(t, hs.upstream.canceled.Load())
				require.EqualValues(t, 1, hs.upstream.calls.Load())
				require.EqualValues(t, 1, hs.concurrency.userReleases.Load())
				require.EqualValues(t, 1, hs.concurrency.accountReleases.Load())
				if tc.partial {
					logs := hs.usageRepo.snapshot()
					require.Len(t, logs, 1)
					require.Equal(t, 17, logs[0].InputTokens)
				} else {
					require.Empty(t, hs.usageRepo.snapshot(), "a failed zero-usage result could trigger per-request billing")
				}
			})
		}
	}
}

func TestGatewayNonStreamDrainDelegatedUsage(t *testing.T) {
	for _, endpoint := range []string{EndpointResponses, EndpointChatCompletions} {
		t.Run(endpoint, func(t *testing.T) {
			hs := newCompositePoolMessagesHarness(t, []*service.Account{poolKimiAccount(42401, 41011, 0)})
			hs.handler.cfg.Gateway.NonStreamClientDisconnectTimeout = 30
			body, forward := poolResponsesBody(), hs.handler.Responses
			if endpoint == EndpointChatCompletions {
				body, forward = poolChatCompletionsBody(), hs.handler.ChatCompletions
			}
			c, _ := hs.newRequest(t, endpoint, body, service.PlatformAnthropic, service.PlatformKimi)
			ctx, cancel := context.WithCancel(c.Request.Context())
			defer cancel()
			c.Request = c.Request.WithContext(ctx)
			hs.openAIUpstream.respond = func(compositePoolUpstreamCall, int) *http.Response {
				// This transport stub does not run NewUpstreamAttemptContext.
				// Simulate its admission and release around a late response.
				drain := service.NonStreamDisconnectDrainFromContext(c.Request.Context())
				require.NotNil(t, drain)
				cancel()
				require.True(t, drain.Begin())
				drain.End()
				return chatCompletionsOKResponse("kimi-k3", 11, 7)
			}
			want := service.NonStreamDrainStats()
			forward(c)
			want.Completed++
			require.Equal(t, want, service.NonStreamDrainStats())
			require.Len(t, hs.openAIUpstream.snapshot(), 1)
			require.Len(t, hs.usageRepo.snapshot(), 1)
		})
	}
}

// disconnectAndHold 等上游收到请求后让客户端断开，并断言断开后上游未被取消、名额未释放。
func (hs *drainMessagesHarness) disconnectAndHold(t *testing.T, cancelClient context.CancelFunc) {
	t.Helper()
	select {
	case <-hs.upstream.received:
	case <-time.After(5 * time.Second):
		t.Fatal("upstream never received the request")
	}
	before := service.NonStreamDrainStats()
	cancelClient()
	require.Eventually(t, func() bool {
		return service.NonStreamDrainStats().Active == before.Active+1
	}, time.Second, time.Millisecond)
	time.Sleep(300 * time.Millisecond)
	require.False(t, hs.upstream.canceled.Load(), "upstream request must survive the client disconnect")
	require.Equal(t, int32(0), hs.concurrency.userReleases.Load(), "user slot must stay held while waiting for upstream")
	require.Equal(t, int32(0), hs.concurrency.accountReleases.Load(), "account slot must stay held while waiting for upstream")
	require.Empty(t, hs.usageRepo.snapshot())
}

func (hs *drainMessagesHarness) releaseAndWait(t *testing.T, done <-chan struct{}) {
	t.Helper()
	close(hs.upstream.release)
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("handler did not return after upstream finished")
	}
}

func runDrainBillsAfterUpstreamFinishes(t *testing.T, passthrough bool) {
	want := service.NonStreamDrainStats()
	hs := newDrainMessagesHarnessWith(t, drainHarnessOptions{timeoutSeconds: 1800, passthrough: passthrough})
	clientCtx, cancelClient := context.WithCancel(context.Background())
	defer cancelClient()

	done := hs.serve(clientCtx)
	hs.disconnectAndHold(t, cancelClient)
	hs.releaseAndWait(t, done)
	want.Completed++
	require.Equal(t, want, service.NonStreamDrainStats())

	require.Eventually(t, func() bool { return len(hs.usageRepo.snapshot()) == 1 }, 5*time.Second, 10*time.Millisecond, "usage must be recorded after the client left")
	time.Sleep(100 * time.Millisecond)
	logs := hs.usageRepo.snapshot()
	require.Len(t, logs, 1, "exactly one usage log")
	require.Equal(t, 321, logs[0].InputTokens)
	require.Equal(t, 45, logs[0].OutputTokens)
	require.Positive(t, logs[0].TotalCost)
	require.Equal(t, int32(1), hs.upstream.calls.Load(), "no failover or retry after the client left")
	require.Equal(t, int32(1), hs.concurrency.userReleases.Load(), "user slot released exactly once")
	require.Equal(t, int32(1), hs.concurrency.accountReleases.Load(), "account slot released exactly once")

	billed := hs.logs.FilterMessage("gateway.nonstream_client_disconnected_billed").All()
	require.Len(t, billed, 1)
	fields := billed[0].ContextMap()
	require.Equal(t, int64(9701), fields["account_id"])
	require.Equal(t, int64(321), fields["input_tokens"])
	require.Empty(t, hs.logs.FilterMessage("gateway.nonstream_client_disconnected_unbilled").All())
}

func TestGatewayMessagesNonStreamClientDisconnect_BillsAfterUpstreamFinishes(t *testing.T) {
	runDrainBillsAfterUpstreamFinishes(t, true)
}

// 非 passthrough：走 gateway_forward 的 handleNonStreamingResponse。
func TestGatewayMessagesNonStreamClientDisconnect_NonPassthroughBillsAfterUpstreamFinishes(t *testing.T) {
	runDrainBillsAfterUpstreamFinishes(t, false)
}

// 客户端断开后上游返回 502：不换号、不同账号重试，不写使用记录，名额各释放一次，打未计费 Warn。
func TestGatewayMessagesNonStreamClientDisconnect_UpstreamErrorAfterDisconnect(t *testing.T) {
	for _, tc := range []struct {
		name        string
		passthrough bool
	}{{"passthrough", true}, {"non-passthrough", false}} {
		t.Run(tc.name, func(t *testing.T) {
			want := service.NonStreamDrainStats()
			hs := newDrainMessagesHarnessWith(t, drainHarnessOptions{timeoutSeconds: 1800, passthrough: tc.passthrough, failStatus: http.StatusBadGateway})
			clientCtx, cancelClient := context.WithCancel(context.Background())
			defer cancelClient()

			done := hs.serve(clientCtx)
			hs.disconnectAndHold(t, cancelClient)
			hs.releaseAndWait(t, done)
			want.Unbilled++
			require.Equal(t, want, service.NonStreamDrainStats())

			time.Sleep(200 * time.Millisecond)
			require.Equal(t, int32(1), hs.upstream.calls.Load(), "no account switch or same-account retry after the client left")
			require.Empty(t, hs.usageRepo.snapshot(), "no usage log for an upstream error")
			require.Equal(t, int32(1), hs.concurrency.userReleases.Load(), "user slot released exactly once")
			require.Equal(t, int32(1), hs.concurrency.accountReleases.Load(), "account slot released exactly once")

			unbilled := hs.logs.FilterMessage("gateway.nonstream_client_disconnected_unbilled").All()
			require.Len(t, unbilled, 1)
			require.Equal(t, zapcore.WarnLevel, unbilled[0].Level)
			fields := unbilled[0].ContextMap()
			require.Equal(t, "upstream_status", fields["reason"])
			require.Equal(t, int64(http.StatusBadGateway), fields["upstream_status_code"])
			require.Equal(t, int64(9701), fields["account_id"])
			require.Equal(t, "drain-acct", fields["account_name"])
			require.Equal(t, "claude-sonnet-4.5", fields["model"])
			require.GreaterOrEqual(t, fields["waited_after_disconnect_ms"], int64(250))
			require.Empty(t, hs.logs.FilterMessage("gateway.nonstream_client_disconnected_billed").All())
		})
	}
}

func TestGatewayMessagesNonStreamClientDisconnect_DisabledKeepsOldBehavior(t *testing.T) {
	before := service.NonStreamDrainStats()
	hs := newDrainMessagesHarness(t, 0)
	clientCtx, cancelClient := context.WithCancel(context.Background())
	defer cancelClient()

	done := hs.serve(clientCtx)
	select {
	case <-hs.upstream.received:
	case <-time.After(5 * time.Second):
		t.Fatal("upstream never received the request")
	}

	cancelClient()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("handler did not return after the client left")
	}
	require.True(t, hs.upstream.canceled.Load(), "with the feature off the upstream request follows the client")
	require.Equal(t, int32(1), hs.upstream.calls.Load(), "no failover after the client left")
	time.Sleep(100 * time.Millisecond)
	require.Empty(t, hs.usageRepo.snapshot())
	require.Equal(t, int32(1), hs.concurrency.userReleases.Load())
	require.Equal(t, int32(1), hs.concurrency.accountReleases.Load())
	require.Equal(t, before, service.NonStreamDrainStats())
}

func TestGatewayMessagesNonStreamClientDisconnect_TimeoutReleasesSlots(t *testing.T) {
	want := service.NonStreamDrainStats()
	hs := newDrainMessagesHarness(t, 1)
	client, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := hs.serve(client)
	hs.disconnectAndHold(t, cancel)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		close(hs.upstream.release)
		t.Fatal("timeout failed to cancel the upstream request")
	}
	want.TimedOut++
	require.Equal(t, want, service.NonStreamDrainStats())
	require.True(t, hs.upstream.canceled.Load())
	require.Equal(t, int32(1), hs.upstream.calls.Load())
	require.Equal(t, int32(1), hs.concurrency.userReleases.Load())
	require.Equal(t, int32(1), hs.concurrency.accountReleases.Load())
	require.Empty(t, hs.usageRepo.snapshot())
	entries := hs.logs.FilterMessage("gateway.nonstream_client_disconnected_unbilled").All()
	require.Len(t, entries, 1)
	require.Equal(t, "drain_timeout", entries[0].ContextMap()["reason"])
}

func TestGatewayMessagesNonStreamClientDisconnect_LiveLimitRejectsSecondDrain(t *testing.T) {
	want := service.NonStreamDrainStats()
	first := newDrainMessagesHarness(t, 0)
	second := newDrainMessagesHarness(t, 0)
	settings := service.NewSettingService(&oauthCaptchaSettingRepo{values: map[string]string{
		"non_stream_drain_settings": `{"timeout_seconds":30,"max_concurrent":1}`,
	}}, first.handler.cfg)
	_, err := settings.GetAllSettings(context.Background())
	require.NoError(t, err)
	first.handler.settingService, second.handler.settingService = settings, settings

	client, cancel := context.WithCancel(context.Background())
	done := first.serve(client)
	defer first.releaseAndWait(t, done)
	first.disconnectAndHold(t, cancel)
	other, disconnect := context.WithCancel(context.Background())
	defer disconnect()
	rejected := second.serve(other)
	select {
	case <-second.upstream.received:
	case <-time.After(5 * time.Second):
		t.Fatal("a connected request was blocked by the drain limit")
	}
	disconnect()
	select {
	case <-rejected:
	case <-time.After(5 * time.Second):
		close(second.upstream.release)
		t.Fatal("the excess drain was not cancelled")
	}
	want.Active++
	want.Rejected++
	require.Equal(t, want, service.NonStreamDrainStats())
	require.False(t, first.upstream.canceled.Load())
	require.True(t, second.upstream.canceled.Load())
	require.Equal(t, int32(1), second.upstream.calls.Load())
	require.Equal(t, int32(1), second.concurrency.userReleases.Load())
	require.Equal(t, int32(1), second.concurrency.accountReleases.Load())
	require.Empty(t, second.usageRepo.snapshot())
	entries := second.logs.FilterMessage("gateway.nonstream_client_disconnected_unbilled").All()
	require.Len(t, entries, 1)
	require.Equal(t, "drain_rejected", entries[0].ContextMap()["reason"])
}
