package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	pkghttputil "github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// attemptDrainingUpstream 模拟生产 transport（repository.doUpstreamRequest）的上游生命周期：
// 每次尝试用 NewUpstreamAttemptContext 派生 attempt context，再发往本地测试服务器。
type attemptDrainingUpstream struct {
	target       *url.URL
	defaultDrain time.Duration
}

func (u *attemptDrainingUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	ctx, cancel := pkghttputil.NewUpstreamAttemptContext(req.Context(), u.defaultDrain)
	out := req.Clone(ctx)
	out.URL.Scheme = u.target.Scheme
	out.URL.Host = u.target.Host
	out.Host = ""
	out.RequestURI = ""
	resp, err := http.DefaultClient.Do(out)
	if err != nil {
		cancel()
		return nil, err
	}
	resp.Body = &cancelOnCloseReadCloser{ReadCloser: resp.Body, cancel: cancel}
	return resp, nil
}

func (u *attemptDrainingUpstream) DoWithTLS(req *http.Request, proxyURL string, accountID int64, accountConcurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxyURL, accountID, accountConcurrency)
}

type cancelOnCloseReadCloser struct {
	io.ReadCloser
	cancel context.CancelFunc
	once   sync.Once
}

func (b *cancelOnCloseReadCloser) Close() error {
	err := b.ReadCloser.Close()
	b.once.Do(b.cancel)
	return err
}

// blockingAnthropicUpstream 在收到请求后阻塞，直到测试放行或请求被取消。
type blockingAnthropicUpstream struct {
	server   *httptest.Server
	received chan struct{}
	release  chan struct{}
	canceled chan struct{}
}

const nonStreamDrainUpstreamJSON = `{"id":"msg_drain","type":"message","model":"claude-3-5-sonnet-latest","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":120,"output_tokens":34,"cache_read_input_tokens":5}}`

func newBlockingAnthropicUpstream(t *testing.T) *blockingAnthropicUpstream {
	t.Helper()
	u := &blockingAnthropicUpstream{
		received: make(chan struct{}),
		release:  make(chan struct{}),
		canceled: make(chan struct{}),
	}
	var receivedOnce, canceledOnce sync.Once
	u.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		receivedOnce.Do(func() { close(u.received) })
		select {
		case <-u.release:
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("x-request-id", "rid-drain")
			_, _ = io.WriteString(w, nonStreamDrainUpstreamJSON)
		case <-r.Context().Done():
			canceledOnce.Do(func() { close(u.canceled) })
		}
	}))
	t.Cleanup(u.server.Close)
	return u
}

func (u *blockingAnthropicUpstream) httpUpstream(t *testing.T) *attemptDrainingUpstream {
	t.Helper()
	target, err := url.Parse(u.server.URL)
	require.NoError(t, err)
	// 生产默认的流式存活时间；非流式开启续跑后应使用自己的上限而不是它。
	return &attemptDrainingUpstream{target: target, defaultDrain: 30 * time.Second}
}

type forwardOutcome struct {
	result *ForwardResult
	err    error
}

func startNonStreamPassthroughForward(t *testing.T, upstream *blockingAnthropicUpstream, clientCtx context.Context) (<-chan forwardOutcome, *httptest.ResponseRecorder) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil).WithContext(clientCtx)

	svc := &GatewayService{
		cfg:              &config.Config{},
		httpUpstream:     upstream.httpUpstream(t),
		rateLimitService: &RateLimitService{},
	}
	body := []byte(`{"model":"claude-3-5-sonnet-latest","stream":false,"messages":[{"role":"user","content":[{"type":"text","text":"hello"}]}]}`)
	done := make(chan forwardOutcome, 1)
	go func() {
		result, err := svc.forwardAnthropicAPIKeyPassthrough(clientCtx, c, newAnthropicAPIKeyAccountForTest(), body, "claude-3-5-sonnet-latest", "claude-3-5-sonnet-latest", false, time.Now())
		done <- forwardOutcome{result: result, err: err}
	}()
	return done, rec
}

func waitClosed(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func waitOutcome(t *testing.T, ch <-chan forwardOutcome) forwardOutcome {
	t.Helper()
	select {
	case out := <-ch:
		return out
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for Forward to return")
		return forwardOutcome{}
	}
}

func TestNonStreamDisconnectDrain_ClientCancelKeepsUpstreamAndReturnsUsage(t *testing.T) {
	upstream := newBlockingAnthropicUpstream(t)
	clientCtx, cancelClient := context.WithCancel(context.Background())
	defer cancelClient()
	drainCtx, drain := WithNonStreamDisconnectDrain(clientCtx, 5*time.Second)
	require.NotNil(t, drain)
	defer drain.Stop()

	done, _ := startNonStreamPassthroughForward(t, upstream, drainCtx)
	waitClosed(t, upstream.received, "upstream request")

	cancelClient()
	// 客户端已断开：上游请求不能跟着被取消。
	select {
	case <-upstream.canceled:
		t.Fatal("upstream request was cancelled after the client disconnected")
	case out := <-done:
		t.Fatalf("Forward returned before upstream finished: result=%v err=%v", out.result, out.err)
	case <-time.After(300 * time.Millisecond):
	}
	disconnectedAt, ok := drain.DisconnectedAt()
	require.True(t, ok)

	close(upstream.release)
	out := waitOutcome(t, done)
	require.NoError(t, out.err)
	require.NotNil(t, out.result)
	require.Equal(t, 120, out.result.Usage.InputTokens)
	require.Equal(t, 34, out.result.Usage.OutputTokens)
	require.Equal(t, 5, out.result.Usage.CacheReadInputTokens)
	require.Equal(t, "rid-drain", out.result.RequestID)
	require.False(t, out.result.Stream)
	require.GreaterOrEqual(t, time.Since(disconnectedAt), 300*time.Millisecond)
}

func TestNonStreamDisconnectDrain_DisabledCancelsUpstreamWithClient(t *testing.T) {
	upstream := newBlockingAnthropicUpstream(t)
	clientCtx, cancelClient := context.WithCancel(context.Background())
	defer cancelClient()

	// 未开启续跑（如 OpenAI 网关入口或配置为 0）：保持原行为，客户端断开即取消上游。
	done, _ := startNonStreamPassthroughForward(t, upstream, clientCtx)
	waitClosed(t, upstream.received, "upstream request")

	cancelClient()
	waitClosed(t, upstream.canceled, "upstream cancellation")
	out := waitOutcome(t, done)
	require.Error(t, out.err)
	require.Nil(t, out.result)
}

func TestNonStreamDisconnectDrain_TimeoutCancelsUpstream(t *testing.T) {
	upstream := newBlockingAnthropicUpstream(t)
	clientCtx, cancelClient := context.WithCancel(context.Background())
	defer cancelClient()
	const drainTimeout = 400 * time.Millisecond
	drainCtx, drain := WithNonStreamDisconnectDrain(clientCtx, drainTimeout)
	require.NotNil(t, drain)
	defer drain.Stop()

	done, _ := startNonStreamPassthroughForward(t, upstream, drainCtx)
	waitClosed(t, upstream.received, "upstream request")

	cancelledAt := time.Now()
	cancelClient()
	// 上游一直不返回：超过后台等待上限后上游请求被取消（而不是沿用 30s 的流式默认值）。
	waitClosed(t, upstream.canceled, "upstream cancellation after drain timeout")
	require.GreaterOrEqual(t, time.Since(cancelledAt), drainTimeout)
	require.Less(t, time.Since(cancelledAt), 10*time.Second)
	out := waitOutcome(t, done)
	require.Error(t, out.err)
	require.Nil(t, out.result)
}

func TestDetachStreamUpstreamContext_NonStreamDrainPolicy(t *testing.T) {
	t.Run("non-stream without drain follows client", func(t *testing.T) {
		clientCtx, cancel := context.WithCancel(context.Background())
		upstreamCtx, release := detachStreamUpstreamContext(clientCtx, false)
		defer release()
		cancel()
		require.Error(t, upstreamCtx.Err())
	})

	t.Run("non-stream with drain survives client cancel until its own timeout", func(t *testing.T) {
		clientCtx, cancel := context.WithCancel(context.Background())
		drainCtx, drain := WithNonStreamDisconnectDrain(clientCtx, 200*time.Millisecond)
		defer drain.Stop()
		upstreamCtx, release := detachStreamUpstreamContext(drainCtx, false)
		defer release()
		attemptCtx, releaseAttempt := pkghttputil.NewUpstreamAttemptContext(upstreamCtx, time.Hour)
		defer releaseAttempt()

		cancel()
		require.NoError(t, upstreamCtx.Err())
		require.NoError(t, attemptCtx.Err())
		require.Eventually(t, func() bool { return attemptCtx.Err() != nil }, 5*time.Second, 10*time.Millisecond)
	})

	t.Run("stream keeps the default drain even when a non-stream drain is attached", func(t *testing.T) {
		clientCtx, cancel := context.WithCancel(context.Background())
		drainCtx, drain := WithNonStreamDisconnectDrain(clientCtx, 50*time.Millisecond)
		defer drain.Stop()
		upstreamCtx, release := detachStreamUpstreamContext(drainCtx, true)
		defer release()
		attemptCtx, releaseAttempt := pkghttputil.NewUpstreamAttemptContext(upstreamCtx, time.Hour)
		defer releaseAttempt()

		cancel()
		time.Sleep(300 * time.Millisecond)
		require.NoError(t, attemptCtx.Err(), "stream drain must use the transport default, not the non-stream timeout")
	})

	t.Run("buffered stream follows the non-stream client policy", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			want := NonStreamDrainStats()
			client, cancel := context.WithCancel(context.Background())
			ctx, drain := WithNonStreamDisconnectDrain(client, time.Minute)
			defer drain.Stop()
			drain.BufferedUpstream = true
			upstream, _ := detachStreamUpstreamContext(ctx, true)
			attempt, release := pkghttputil.NewUpstreamAttemptContext(upstream, time.Hour)
			defer release()
			cancel()
			synctest.Wait()
			require.Equal(t, want.Active+1, NonStreamDrainStats().Active)
			time.Sleep(time.Minute)
			synctest.Wait()
			require.ErrorIs(t, attempt.Err(), context.Canceled)
			want.TimedOut++
			require.Equal(t, want, NonStreamDrainStats())
		})
	})
}

func TestWithNonStreamDisconnectDrain_DisabledAndDisconnectTime(t *testing.T) {
	ctx := context.Background()
	got, drain := WithNonStreamDisconnectDrain(ctx, 0)
	require.Nil(t, drain)
	require.Equal(t, ctx, got)
	require.Nil(t, NonStreamDisconnectDrainFromContext(got))

	clientCtx, cancel := context.WithCancel(context.Background())
	drainCtx, drain := WithNonStreamDisconnectDrain(clientCtx, time.Minute)
	require.NotNil(t, drain)
	require.Same(t, drain, NonStreamDisconnectDrainFromContext(drainCtx))
	_, ok := drain.DisconnectedAt()
	require.False(t, ok)
	cancel()
	require.Eventually(t, func() bool { _, ok := drain.DisconnectedAt(); return ok }, time.Second, 5*time.Millisecond)
	drain.Stop()
	drain.Stop() // idempotent
}

func TestNonStreamDrainRuntimeLimitAndStats(t *testing.T) {
	before := NonStreamDrainStats()
	newAttempt := func(timeout time.Duration) (context.CancelFunc, context.Context, context.CancelFunc, *NonStreamDisconnectDrain) {
		client, cancelClient := context.WithCancel(context.Background())
		ctx, drain := WithNonStreamDisconnectDrain(client, timeout)
		drain.SetRuntimeLimit(func() int { return 1 })
		upstream, _ := detachStreamUpstreamContext(ctx, false)
		attempt, release := pkghttputil.NewUpstreamAttemptContext(upstream, time.Second)
		return cancelClient, attempt, release, drain
	}
	cancel1, attempt1, release1, drain1 := newAttempt(time.Second)
	cancel2, attempt2, release2, drain2 := newAttempt(time.Second)
	defer drain1.Stop()
	defer drain2.Stop()
	defer release1()
	defer release2()
	require.Equal(t, before.Active, NonStreamDrainStats().Active, "online attempts do not use drain capacity")
	cancel1()
	require.Eventually(t, func() bool { return NonStreamDrainStats().Active == before.Active+1 }, time.Second, time.Millisecond)
	cancel2()
	require.Eventually(t, func() bool { return attempt2.Err() != nil }, time.Second, time.Millisecond)
	require.NoError(t, attempt1.Err())
	require.Equal(t, before.Rejected+1, NonStreamDrainStats().Rejected)
	require.Equal(t, "drain_rejected", drain2.CancellationReason())
	require.False(t, drain2.MarkBilling())
	drain2.TimedOut()
	release1()
	require.False(t, drain1.Begin(), "a closed attempt cannot reacquire capacity")
	require.True(t, drain1.MarkBilling())
	require.False(t, drain1.MarkBilling())
	drain1.Stop()
	drain2.Stop()
	before.Rejected++
	before.Completed++
	require.Equal(t, before, NonStreamDrainStats())
}

func TestNonStreamDrainTimeoutAndUnbilledStats(t *testing.T) {
	before := NonStreamDrainStats()
	client, cancel := context.WithCancel(context.Background())
	ctx, drain := WithNonStreamDisconnectDrain(client, 30*time.Millisecond)
	upstream, _ := detachStreamUpstreamContext(ctx, false)
	attempt, release := pkghttputil.NewUpstreamAttemptContext(upstream, time.Second)
	cancel()
	waitClosed(t, attempt.Done(), "drain timeout")
	require.Equal(t, before.Active, NonStreamDrainStats().Active, "timeout must release capacity before body close")
	require.False(t, drain.MarkBilling(), "late results cannot overwrite a timeout")
	release()
	drain.Stop()
	afterTimeout := NonStreamDrainStats()
	require.Equal(t, before.TimedOut+1, afterTimeout.TimedOut)
	require.Equal(t, before.Unbilled, afterTimeout.Unbilled)
	require.Equal(t, before.Active, afterTimeout.Active)

	client, cancel = context.WithCancel(context.Background())
	ctx, drain = WithNonStreamDisconnectDrain(client, time.Second)
	upstream, _ = detachStreamUpstreamContext(ctx, false)
	_, release = pkghttputil.NewUpstreamAttemptContext(upstream, time.Second)
	cancel()
	require.Eventually(t, func() bool { return NonStreamDrainStats().Active == before.Active+1 }, time.Second, time.Millisecond)
	release()
	drain.Stop()
	require.False(t, drain.MarkBilling())
	drain.TimedOut()
	require.Equal(t, before.Unbilled+1, NonStreamDrainStats().Unbilled)
	require.Equal(t, afterTimeout.TimedOut, NonStreamDrainStats().TimedOut)
	require.Equal(t, before.Completed, NonStreamDrainStats().Completed)
	require.Equal(t, before.Active, NonStreamDrainStats().Active)
}

func TestNonStreamDrainConcurrentAdmissionUsesLiveLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const requests, capacity = 32, 3
		want := NonStreamDrainStats()
		client, cancel := context.WithCancel(context.Background())
		defer cancel()
		var attempts []context.Context
		var releases []context.CancelFunc
		var drains []*NonStreamDisconnectDrain
		limit := 0
		for range requests {
			ctx, drain := WithNonStreamDisconnectDrain(client, time.Minute)
			drain.SetRuntimeLimit(func() int { return limit })
			parent, _ := detachUpstreamContext(ctx)
			attempt, release := pkghttputil.NewUpstreamAttemptContext(parent, time.Hour)
			attempts = append(attempts, attempt)
			releases = append(releases, release)
			drains = append(drains, drain)
		}
		require.Equal(t, want, NonStreamDrainStats())
		limit = int(want.Active) + capacity
		cancel()
		synctest.Wait()
		want.Active += capacity
		want.Rejected += requests - capacity
		require.Equal(t, want, NonStreamDrainStats())
		kept := 0
		for i, attempt := range attempts {
			if attempt.Err() == nil {
				kept++
			}
			drains[i].Stop()
			require.False(t, drains[i].Begin())
		}
		synctest.Wait()
		require.Equal(t, capacity, kept)
		for i, attempt := range attempts {
			require.ErrorIs(t, attempt.Err(), context.Canceled, "handler cleanup must cancel unclosed bodies")
			releases[i]()
			drains[i].Stop()
		}
		time.Sleep(2 * time.Minute)
		want.Active -= capacity
		want.Unbilled += capacity
		require.Equal(t, want, NonStreamDrainStats())
	})
}

func TestNonStreamDrainStopBeforeDisconnect(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		before := NonStreamDrainStats()
		client, cancel := context.WithCancel(context.Background())
		ctx, drain := WithNonStreamDisconnectDrain(client, time.Minute)
		upstream, _ := detachStreamUpstreamContext(ctx, false)
		attempt, release := pkghttputil.NewUpstreamAttemptContext(upstream, time.Minute)
		defer release()
		require.False(t, drain.Begin())
		drain.Stop()
		synctest.Wait()
		require.ErrorIs(t, attempt.Err(), context.Canceled)
		require.NoError(t, client.Err())
		retry, releaseRetry := pkghttputil.NewUpstreamAttemptContext(upstream, time.Minute)
		defer releaseRetry()
		require.ErrorIs(t, retry.Err(), context.Canceled)
		cancel()
		synctest.Wait()
		_, disconnected := drain.DisconnectedAt()
		require.False(t, disconnected)
		require.Equal(t, before, NonStreamDrainStats())
	})
}

func TestNonStreamDrainConcurrentTerminalEvents(t *testing.T) {
	const requests = 100
	before := NonStreamDrainStats()
	for range requests {
		client, cancel := context.WithCancel(context.Background())
		_, drain := WithNonStreamDisconnectDrain(client, time.Minute)
		cancel()
		require.True(t, drain.Begin())
		var wg sync.WaitGroup
		wg.Go(drain.End)
		wg.Go(drain.TimedOut)
		wg.Go(func() { drain.MarkBilling() })
		wg.Go(drain.Stop)
		wg.Wait()
	}
	after := NonStreamDrainStats()
	require.Equal(t, before.Active, after.Active)
	require.Equal(t, before.Rejected, after.Rejected)
	require.Equal(t, before.Completed+before.TimedOut+before.Unbilled+requests, after.Completed+after.TimedOut+after.Unbilled)
}

func TestNonStreamDrainNeverStartsAttemptAfterDisconnect(t *testing.T) {
	before := NonStreamDrainStats()
	client, cancel := context.WithCancel(context.Background())
	ctx, drain := WithNonStreamDisconnectDrain(client, time.Second)
	defer drain.Stop()
	cancel()
	upstream, _ := detachStreamUpstreamContext(ctx, false)
	attempt, release := pkghttputil.NewUpstreamAttemptContext(upstream, time.Second)
	defer release()
	require.ErrorIs(t, attempt.Err(), context.Canceled)
	require.Equal(t, before.Active, NonStreamDrainStats().Active)
	require.Equal(t, before.Rejected, NonStreamDrainStats().Rejected)
}

func TestNonStreamDrainDelegatedUpstreamUsesLimit(t *testing.T) {
	before := NonStreamDrainStats()
	client, cancel := context.WithCancel(context.Background())
	ctx, drain := WithNonStreamDisconnectDrain(client, time.Second)
	defer drain.Stop()
	upstream, _ := detachUpstreamContext(ctx)
	attempt, release := pkghttputil.NewUpstreamAttemptContext(upstream, time.Second)
	defer release()
	cancel()
	require.Eventually(t, func() bool { return NonStreamDrainStats().Active == before.Active+1 }, time.Second, time.Millisecond)
	require.NoError(t, attempt.Err())
	release()
	require.Equal(t, before.Active, NonStreamDrainStats().Active)
}

func TestNonStreamDrainDisabledDelegatedUpstream(t *testing.T) {
	before := NonStreamDrainStats()
	client, cancel := context.WithCancel(context.Background())
	ctx := WithNonStreamDrainDisabled(client)
	upstream, release := detachUpstreamContext(ctx)
	defer release()
	attempt, closeAttempt := pkghttputil.NewUpstreamAttemptContext(upstream, time.Hour)
	defer closeAttempt()
	cancel()
	require.ErrorIs(t, attempt.Err(), context.Canceled)
	require.Equal(t, before, NonStreamDrainStats())
}

func TestNonStreamDrainNativeAnthropicPartialUsage(t *testing.T) {
	const prefix = "event: message_start\ndata: " + `{"type":"message_start","message":{"id":"msg_test","usage":{"input_tokens":7}}}` + "\n\n"
	for _, endpoint := range []string{"/v1/chat/completions", "/v1/responses"} {
		for _, tc := range []struct{ name, wire string }{{"empty", ""}, {"partial", prefix}} {
			t.Run(endpoint+"/"+tc.name, func(t *testing.T) {
				client, cancel := context.WithCancel(context.Background())
				ctx, drain := WithNonStreamDisconnectDrain(client, time.Minute)
				defer drain.Stop()
				c, _ := gin.CreateTestContext(httptest.NewRecorder())
				c.Request = httptest.NewRequestWithContext(ctx, http.MethodPost, endpoint, nil)
				cancel()
				resp := &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{},
					Body:       io.NopCloser(io.MultiReader(strings.NewReader(tc.wire), sseTransportFailureReader{context.Canceled})),
				}
				svc := &OpenAIGatewayService{cfg: &config.Config{}}
				var result *OpenAIForwardResult
				var err error
				if endpoint == "/v1/responses" {
					result, err = svc.handleResponsesBufferedFromNativeAnthropic(resp, c, "m", "m", "m", nil, time.Now(), apicompat.ResponsesClientToolMapping{})
				} else {
					result, err = svc.handleCCBufferedFromNativeAnthropic(resp, c, "m", "m", "m", nil, time.Now())
				}
				require.ErrorIs(t, err, context.Canceled)
				if tc.wire == "" {
					require.Nil(t, result)
				} else {
					require.NotNil(t, result)
					require.Equal(t, 7, result.Usage.InputTokens)
				}
			})
		}
	}
}
