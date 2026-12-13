//go:build unit

package service

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type claudeSizeFixtureUpstream struct {
	calls         int
	status        int
	body          string
	closes        int
	cancelAt      int
	cancel        context.CancelFunc
	sizeAfter     int
	lastEncoding  string
	lastWireBytes int64
}

type claudeSizeFixtureBody struct {
	io.Reader
	onClose func()
}

func (b *claudeSizeFixtureBody) Close() error {
	b.onClose()
	return nil
}

type claudeSizeRectifierSettingRepo struct{ SettingRepository }

func (*claudeSizeRectifierSettingRepo) GetValue(_ context.Context, key string) (string, error) {
	if key == SettingKeyRectifierSettings {
		return `{"enabled":true,"thinking_signature_enabled":true,"apikey_signature_enabled":true}`, nil
	}
	return "", ErrSettingNotFound
}

func (*claudeSizeRectifierSettingRepo) GetMultiple(context.Context, []string) (map[string]string, error) {
	return map[string]string{}, nil
}

func TestClaudeRectifierCompressesRebuiltLargeText(t *testing.T) {
	for _, scenario := range []string{"thinking", "tools", "thinking_cancel", "tools_cancel"} {
		t.Run(scenario, func(t *testing.T) {
			stage := strings.TrimSuffix(scenario, "_cancel")
			cancelRetry := strings.HasSuffix(scenario, "_cancel")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			largeText := strings.Repeat("A", 32_000_001)
			content := []map[string]any{{"type": "text", "text": "continue"}}
			messages := []map[string]any{{"role": "user", "content": "fixture"}}
			wantAttempts := 1
			if stage == "thinking" {
				content = append([]map[string]any{{"type": "thinking", "thinking": largeText, "signature": "fixture-valid-signature"}}, content...)
				messages = append(messages, map[string]any{"role": "assistant", "content": content})
			} else {
				wantAttempts = 2
				messages = append(messages,
					map[string]any{"role": "assistant", "content": []map[string]any{{"type": "tool_use", "id": "tool-fixture", "name": "read", "input": map[string]any{}}}},
					map[string]any{"role": "user", "content": []map[string]any{{"type": "tool_result", "tool_use_id": "tool-fixture", "content": largeText}}})
			}
			body, err := json.Marshal(map[string]any{"model": "claude-opus-5-5", "stream": true,
				"thinking": map[string]any{"type": "adaptive"}, "messages": messages})
			require.NoError(t, err)
			parsed, err := ParseGatewayRequest(NewRequestBodyRef(body), PlatformAnthropic)
			require.NoError(t, err)
			upstream := &claudeSizeFixtureUpstream{status: 400, sizeAfter: wantAttempts,
				body: `{"error":{"type":"invalid_request_error","message":"Invalid signature in thinking and tool_result block"}}`}
			if cancelRetry {
				upstream.cancel = cancel
				upstream.cancelAt = wantAttempts
			} else {
				wantAttempts++ // The rebuilt gzip request reaches the upstream.
			}
			repo := &gatewayForwardErrorPolicyRepoStub{}
			cfg := &config.Config{Gateway: config.GatewayConfig{FailoverOn400: true}}
			svc := &GatewayService{cfg: cfg, httpUpstream: upstream,
				settingService:   &SettingService{settingRepo: &claudeSizeRectifierSettingRepo{}},
				rateLimitService: NewRateLimitService(repo, nil, cfg, nil, nil), deferredService: &DeferredService{}}
			account := &Account{ID: 50, Platform: PlatformAnthropic, Type: AccountTypeAPIKey,
				Credentials: map[string]any{"api_key": "fixture-not-real",
					"temp_unschedulable_enabled": true, "temp_unschedulable_rules": []any{map[string]any{
						"error_code": float64(400), "keywords": []any{"signature"}, "duration_minutes": float64(10),
					}}}}
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil).WithContext(ctx)
			result, err := svc.Forward(ctx, c, account, parsed)
			if cancelRetry {
				require.ErrorIs(t, err, context.Canceled)
			} else {
				var sizeErr *ClaudeRequestSizeError
				require.ErrorAs(t, err, &sizeErr)
				require.Equal(t, "text_bytes", sizeErr.Kind)
				require.Equal(t, 400, sizeErr.UpstreamStatus, "decoded text is rejected only by the upstream")
				require.Equal(t, "gzip", upstream.lastEncoding)
				require.Positive(t, upstream.lastWireBytes)
				require.LessOrEqual(t, upstream.lastWireBytes, int64(claudeRequestWireLimit))
			}
			require.Equal(t, wantAttempts, upstream.calls)
			require.Equal(t, wantAttempts, upstream.closes, "all previously received response bodies are closed exactly once")
			require.Nil(t, result)
			require.Zero(t, repo.tempCalls)
			require.Empty(t, repo.modelRateLimitCalls)
			value, exists := c.Get(OpsUpstreamErrorsKey)
			require.True(t, exists)
			events := value.([]*OpsUpstreamErrorEvent)
			require.Len(t, events, wantAttempts)
			require.Equal(t, "signature_error", events[0].Kind)
			if stage == "tools" {
				require.Equal(t, "signature_retry_thinking", events[1].Kind)
			}
			if !cancelRetry {
				require.Equal(t, "request_size", events[len(events)-1].Kind)
			}
		})
	}
}

func (u *claudeSizeFixtureUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	u.calls++
	u.lastEncoding = req.Header.Get("Content-Encoding")
	u.lastWireBytes = req.ContentLength
	_ = req.Body.Close()
	if u.cancel != nil && u.calls == u.cancelAt {
		u.cancel()
	}
	body := u.body
	if u.sizeAfter > 0 && u.calls > u.sizeAfter {
		body = `{"error":{"type":"invalid_request_error","message":"too many total text bytes: 32000100 > 32000000"}}`
	}
	return &http.Response{StatusCode: u.status, Header: http.Header{"Request-Id": []string{"size-fixture"}},
		Body: &claudeSizeFixtureBody{Reader: strings.NewReader(body), onClose: func() { u.closes++ }}}, nil
}

func (u *claudeSizeFixtureUpstream) DoWithTLS(req *http.Request, proxy string, id int64, concurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxy, id, concurrency)
}

func TestClaudeSizeErrorStopsRetriesAndAccountPenalties(t *testing.T) {
	for _, protocol := range []string{"messages", "passthrough", "responses", "chat"} {
		for _, status := range []int{400, 413} {
			t.Run(protocol+http.StatusText(status), func(t *testing.T) {
				upstream := &claudeSizeFixtureUpstream{status: status,
					body: `{"type":"error","error":{"type":"invalid_request_error","message":"too many total text bytes: 41942894 > 32000000"}}`}
				repo := &gatewayForwardErrorPolicyRepoStub{}
				cfg := &config.Config{Gateway: config.GatewayConfig{FailoverOn400: true}}
				svc := &GatewayService{cfg: cfg, httpUpstream: upstream,
					rateLimitService: NewRateLimitService(repo, nil, cfg, nil, nil), deferredService: &DeferredService{}}
				account := &Account{ID: 50, Platform: PlatformAnthropic, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true,
					Credentials: map[string]any{"api_key": "fixture-not-a-real-key",
						"custom_error_codes_enabled": true, "custom_error_codes": []any{float64(429)},
						"temp_unschedulable_enabled": true, "temp_unschedulable_rules": []any{map[string]any{
							"error_code": float64(status), "keywords": []any{"text bytes"}, "duration_minutes": float64(10),
						}},
					}}
				if protocol == "passthrough" {
					account.Extra = map[string]any{"anthropic_passthrough": true}
				}
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
				var result *ForwardResult
				var err error
				switch protocol {
				case "responses":
					result, err = svc.ForwardAsResponses(context.Background(), c, account,
						[]byte(`{"model":"claude-opus-5-5","input":"fixture","stream":true}`), nil)
				case "chat":
					result, err = svc.ForwardAsChatCompletions(context.Background(), c, account,
						[]byte(`{"model":"claude-opus-5-5","messages":[{"role":"user","content":"fixture"}],"stream":true}`), nil)
				default:
					parsed, parseErr := ParseGatewayRequest(NewRequestBodyRef([]byte(`{"model":"claude-opus-5-5","messages":[{"role":"user","content":"fixture"}],"stream":true}`)), PlatformAnthropic)
					require.NoError(t, parseErr)
					result, err = svc.Forward(context.Background(), c, account, parsed)
				}
				var sizeErr *ClaudeRequestSizeError
				require.ErrorAs(t, err, &sizeErr)
				require.Equal(t, 1, upstream.calls)
				require.Nil(t, result, "no billable usage for a rejected request")
				var failover *UpstreamFailoverError
				require.False(t, errors.As(err, &failover))
				require.Zero(t, repo.tempCalls)
				require.Zero(t, repo.overloadCalls)
				require.Empty(t, repo.modelRateLimitCalls)
				require.Empty(t, rec.Body.String(), "handler sends the terminal error")
			})
		}
	}
}
