//go:build unit

package handler

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/testutil"
	coderws "github.com/coder/websocket"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type routingHTTPUpstream struct {
	service.HTTPUpstream
	status int
	seen   []int64
}

type routingWSCache struct {
	testutil.StubGatewayCache
	parent string
	writes atomic.Int32
}

func (c *routingWSCache) GetSessionAccountID(_ context.Context, groupID int64, key string) (int64, error) {
	if groupID == 2 && key == c.parent {
		return 9921, nil
	}
	return 0, service.ErrStickySessionNotFound
}

func (c *routingWSCache) SetSessionAccountID(_ context.Context, _ int64, key string, _ int64, _ time.Duration) error {
	if key == c.parent {
		c.writes.Add(1)
	}
	return nil
}

func TestSessionRoutingWSParentAccount(t *testing.T) {
	cfg := &config.Config{RunMode: config.RunModeSimple}
	cfg.Default.RateMultiplier = 1
	cfg.Gateway.OpenAIWS.Enabled = true
	cfg.Gateway.OpenAIWS.APIKeyEnabled = true
	cfg.Gateway.OpenAIWS.ModeRouterV2Enabled = true
	cfg.Gateway.OpenAIWS.ResponsesWebsocketsV2 = true
	cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 3
	cfg.Gateway.OpenAIWS.WriteTimeoutSeconds = 3
	settings := service.NewSettingService(&contentModerationHandlerSettingRepo{values: map[string]string{
		"gateway_enhancements": `{"rebind_policy":"always","subagent_affinity":"parent"}`,
	}}, cfg)
	_, err := settings.GetAllSettings(context.Background())
	require.NoError(t, err)
	accounts := &openAIWSFailoverHandlerAccountRepoStub{}
	for _, id := range []int64{9921, 9922} {
		accounts.accounts = append(accounts.accounts, service.Account{
			ID: id, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
			Status: service.StatusActive, Schedulable: true, Concurrency: 2, Priority: int(9922 - id),
			Credentials: map[string]any{"api_key": "test"},
			Extra: map[string]any{
				"openai_apikey_responses_websockets_v2_enabled": true,
				"openai_apikey_responses_websockets_v2_mode":    service.OpenAIWSIngressModeHTTPBridge,
			},
		})
	}
	upstream := &wsReplayFailoverUpstream{calls: map[int64]int{}, bodies: map[int64][][]byte{}}
	cache := &routingWSCache{parent: "openai:" + service.DeriveSessionHashFromSeed("parent")}
	billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billing.Stop)
	gateway := service.NewOpenAIGatewayService(accounts, nil, nil, nil, nil, nil, cache, cfg, nil, nil,
		service.NewBillingService(cfg, nil), nil, billing, upstream, &service.DeferredService{}, nil, nil, nil, nil, nil, settings, nil)
	slots := &concurrencyCacheMock{
		acquireUserSlotFn:    func(context.Context, int64, int, string) (bool, error) { return true, nil },
		acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
	}
	h := &OpenAIGatewayHandler{
		gatewayService: gateway, billingCacheService: billing, apiKeyService: &service.APIKeyService{},
		concurrencyHelper: NewConcurrencyHelper(service.NewConcurrencyService(slots), SSEPingFormatNone, time.Second),
	}
	srv := newOpenAIWSHandlerTestServer(t, h, middleware.AuthSubject{UserID: 99, Concurrency: 1})
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, _, err := coderws.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http")+"/openai/v1/responses", nil)
	require.NoError(t, err)
	defer conn.CloseNow()
	frame := `{"type":"response.create","model":"gpt-5.1","input":[{"role":"user","content":"test"}],"client_metadata":{"x-openai-subagent":"worker","x-codex-parent-thread-id":"parent","thread_id":"child"}}`
	require.NoError(t, conn.Write(ctx, coderws.MessageText, []byte(frame)))
	for {
		_, msg, err := conn.Read(ctx)
		require.NoError(t, err)
		if gjson.GetBytes(msg, "type").String() == "response.completed" {
			require.Equal(t, "resp_f1_seed", gjson.GetBytes(msg, "response.id").String())
			break
		}
	}
	upstream.mu.Lock()
	defer upstream.mu.Unlock()
	require.Equal(t, map[int64]int{9921: 1}, upstream.calls)
	require.Zero(t, cache.writes.Load())
}

func (u *routingHTTPUpstream) Do(_ *http.Request, _ string, accountID int64, _ int) (*http.Response, error) {
	u.seen = append(u.seen, accountID)
	status, contentType, body := u.status, "application/json", `{"error":{"message":"upstream failure"}}`
	if status == http.StatusOK {
		contentType = "text/event-stream"
		body = "data: {\"type\":\"response.output_text.delta\",\"delta\":\"visible\"}\n\n" +
			"data: {\"type\":\"response.failed\",\"response\":{\"error\":{\"code\":\"server_error\",\"message\":\"failed\"}}}\n\n"
	}
	return &http.Response{
		StatusCode: status, Header: http.Header{"Content-Type": {contentType}},
		Body: io.NopCloser(strings.NewReader(body)),
	}, nil
}

func TestSessionRoutingHTTPResponses(t *testing.T) {
	for _, tc := range []struct {
		name, policy string
		status       int
		want         int64
	}{
		{"temporary", "hard", 520, 1},
		{"fixed", "fixed", 401, 1},
		{"auth", "hard", 401, 2},
		{"always", "always", 520, 2},
		{"no replay after output", "always", 200, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{RunMode: config.RunModeSimple}
			repo := &contentModerationHandlerSettingRepo{values: map[string]string{
				"gateway_enhancements": `{"rebind_policy":"legacy","model_rebind":{"gpt-5.1":"` + tc.policy + `"}}`,
			}}
			settings := service.NewSettingService(repo, cfg)
			_, err := settings.GetAllSettings(context.Background())
			require.NoError(t, err)
			cache := &stickyWritebackCache{accountID: 1}
			upstream := &routingHTTPUpstream{status: tc.status}
			h := newOpenAIResponsesFailoverTestHandler(t, upstream)
			accounts := openAIImagesFailoverAccountRepo{accounts: []service.Account{
				{ID: 1, Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth, Status: service.StatusActive, Schedulable: true, Priority: 1, Credentials: map[string]any{"access_token": "a"}},
				{ID: 2, Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth, Status: service.StatusActive, Schedulable: true, Priority: 0, Credentials: map[string]any{"access_token": "b"}},
			}}
			h.gatewayService = service.NewOpenAIGatewayService(accounts, nil, nil, nil, nil, nil, cache, cfg, nil, nil,
				nil, nil, nil, upstream, nil, nil, nil, nil, nil, nil, settings, nil)
			c, rec := newOpenAIResponsesFailoverTestContext(t, nil)
			c.Request.Header.Set("session-id", "routing-test")
			if tc.status == http.StatusOK {
				body := `{"model":"gpt-5.1","stream":true,"input":"hello"}`
				c.Request.Body = io.NopCloser(strings.NewReader(body))
				c.Request.ContentLength = int64(len(body))
			}
			h.Responses(c)
			if tc.status == http.StatusOK {
				require.Contains(t, rec.Body.String(), "visible")
				require.Equal(t, []int64{1}, upstream.seen)
			} else {
				require.Equal(t, []int64{1, 2}, upstream.seen, rec.Body.String())
			}
			require.Equal(t, tc.want, cache.accountID)
		})
	}
}
