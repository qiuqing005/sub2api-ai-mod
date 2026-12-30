package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func antigravityIdentityAccount() *Account {
	a := newAntigravityCompatAccount(AccountTypeOAuth)
	a.Extra = map[string]any{
		antigravitySessionReuseKey: true, antigravityFingerprintCleaningKey: true,
		antigravityFingerprintConvergenceKey: true, antigravityExperimentalConvergenceKey: true,
		"enable_tls_fingerprint": true,
	}
	return a
}

func TestAntigravitySessionIdentityIsolation(t *testing.T) {
	identity := antigravityRequestIdentity{session: "project-session", nonce: "attempt-1"}
	first := antigravityScopedSession(1, 11, identity, true)
	identity.nonce = "attempt-2"
	require.Equal(t, first, antigravityScopedSession(1, 11, identity, true))
	require.NotEqual(t, first, antigravityScopedSession(2, 11, identity, true))
	require.NotEqual(t, first, antigravityScopedSession(1, 12, identity, true))
	require.NotEqual(t, first, antigravityScopedSession(1, 11, identity, false))
	require.NotContains(t, first, identity.session)
	unknown := antigravityScopedSession(1, 0, identity, true)
	identity.nonce = "attempt-3"
	require.NotEqual(t, unknown, antigravityScopedSession(1, 0, identity, true))
	identity.session = ""
	missing := antigravityScopedSession(1, 11, identity, true)
	identity.nonce = "attempt-4"
	require.NotEqual(t, missing, antigravityScopedSession(1, 11, identity, true))
}

func TestAntigravityClientSessionSources(t *testing.T) {
	for _, tc := range []struct{ body, want string }{
		{`{"metadata":{"user_id":"same-user"},"messages":[{"role":"user","content":"hello"}]}`, ""},
		{`{"metadata":{"session_id":"session-a"}}`, "session-a"},
		{`{"client_metadata":{"thread_id":"session-a"}}`, "session-a"},
		{`{"sessionId":"session-a"}`, "session-a"},
		{`{"conversation":{"id":"session-a"}}`, "session-a"},
		{`{"metadata":{"user_id":"{\"device_id\":\"device\",\"session_id\":\"session-a\"}"}}`, "session-a"},
		{`{"session_id":{"malformed":true}}`, ""},
		{`{"session_id":"bad\nvalue"}`, ""},
		{`{"metadata":{"session_id":"` + strings.Repeat("x", 513) + `"}}`, ""},
	} {
		require.Equal(t, tc.want, antigravityClientSession(nil, []byte(tc.body)))
	}
	for _, header := range []string{"Session-Id", "session_id", "conversation_id", "Thread-Id"} {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/", nil)
		c.Request.Header.Set(header, "header-session")
		require.Equal(t, "header-session", antigravityClientSession(c, []byte(`{"session_id":"body-session"}`)))
	}
}

func TestAntigravityIdentityPreservesSemanticPayload(t *testing.T) {
	body := []byte(`{"project":"keep-project","model":"keep-model","requestId":"old-request","userAgent":"external","requestType":"web_search","request":{"sessionId":"raw-session","session_id":"alias","metadata":{"user_id":"private-user","session_id":"alias","business_flag":true},"client_metadata":{"installation_id":"private-device"},"systemInstruction":{"parts":[{"text":"device_id must stay"}]},"contents":[{"role":"user","parts":[{"text":"session_id in content must stay"},{"functionCall":{"name":"lookup","args":{"n":9007199254740993}},"thoughtSignature":"signed-value"},{"functionResponse":{"name":"lookup","response":{"user_id":"must-stay"}}}]}],"tools":[{"functionDeclarations":[{"name":"lookup","parameters":{"type":"object"}}]}],"generationConfig":{"maxOutputTokens":512}}}`)
	options := antigravityIdentityAccount().antigravityIdentityOptions()
	cleaned, err := normalizeAntigravityIdentityBody(body, options, "-123")
	require.NoError(t, err)
	for _, path := range []string{"project", "model", "requestType", "request.systemInstruction", "request.contents", "request.tools", "request.generationConfig", "request.metadata.business_flag"} {
		require.Equal(t, gjson.GetBytes(body, path).Raw, gjson.GetBytes(cleaned, path).Raw, path)
	}
	require.Equal(t, "-123", gjson.GetBytes(cleaned, "request.sessionId").String())
	for _, path := range []string{"request.session_id", "request.client_metadata", "request.metadata.user_id", "request.metadata.session_id"} {
		require.False(t, gjson.GetBytes(cleaned, path).Exists(), path)
	}
	require.Equal(t, "raw-session", gjson.GetBytes(body, "request.sessionId").String(), "input must not be mutated")
	require.Equal(t, "antigravity", gjson.GetBytes(cleaned, "userAgent").String())
	require.NotEqual(t, "old-request", gjson.GetBytes(cleaned, "requestId").String())
	unchanged, err := normalizeAntigravityIdentityBody(body, antigravityIdentityOptions{}, "-123")
	require.NoError(t, err)
	require.Equal(t, body, unchanged)
	_, err = normalizeAntigravityIdentityBody([]byte(`{"request":null}`), options, "-123")
	require.Error(t, err)
}

func TestAntigravityIdentityPlatformGate(t *testing.T) {
	for _, platform := range []string{PlatformAnthropic, PlatformOpenAI, PlatformGemini, PlatformAntigravity} {
		for _, kind := range []string{AccountTypeOAuth, AccountTypeAPIKey, AccountTypeUpstream} {
			a := antigravityIdentityAccount()
			a.Platform, a.Type = platform, kind
			require.Equal(t, platform == PlatformAntigravity && kind == AccountTypeOAuth, a.antigravityIdentityOptions().enabled())
		}
	}
	var absent *Account
	require.False(t, absent.antigravityIdentityOptions().enabled())
}

func TestAntigravityIdentityOptionBoundaries(t *testing.T) {
	body := []byte(`{"project":"p","userAgent":"original-agent","requestId":"original-request","request":{"sessionId":"original-session","session_id":"alias","client_metadata":{"device_id":"private-device"},"contents":[]}}`)
	for _, tc := range []struct {
		name    string
		options antigravityIdentityOptions
		session string
		clean   bool
		project bool
	}{
		{"reuse", antigravityIdentityOptions{reuse: true}, "-123", false, false},
		{"cleaning", antigravityIdentityOptions{clean: true}, "original-session", true, false},
		{"convergence", antigravityIdentityOptions{converge: true}, "-123", false, true},
		{"experimental", antigravityIdentityOptions{experimental: true}, "-123", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := normalizeAntigravityIdentityBody(body, tc.options, "-123")
			require.NoError(t, err)
			require.Equal(t, tc.session, gjson.GetBytes(got, "request.sessionId").String())
			require.Equal(t, !tc.clean, gjson.GetBytes(got, "request.client_metadata").Exists())
			require.Equal(t, !tc.options.experimental, gjson.GetBytes(got, "request.session_id").Exists())
			if tc.project {
				require.Equal(t, "antigravity", gjson.GetBytes(got, "userAgent").String())
				require.NotEqual(t, "original-request", gjson.GetBytes(got, "requestId").String())
			} else {
				require.Equal(t, "original-agent", gjson.GetBytes(got, "userAgent").String())
				require.Equal(t, "original-request", gjson.GetBytes(got, "requestId").String())
			}
		})
	}
}

type antigravityIdentityCapture struct {
	HTTPUpstream
	bodies   [][]byte
	profiles []*tlsfingerprint.Profile
	proxies  []string
	requests []*http.Request
}

func (u *antigravityIdentityCapture) capture(req *http.Request, proxy string, profile *tlsfingerprint.Profile) (*http.Response, error) {
	body, err := readUpstreamRequestBody(req)
	if err != nil {
		return nil, err
	}
	_ = req.Body.Close()
	u.bodies = append(u.bodies, body)
	u.profiles = append(u.profiles, profile)
	u.proxies = append(u.proxies, proxy)
	u.requests = append(u.requests, req)
	return antigravityCompatSuccessResponse(), nil
}

func (u *antigravityIdentityCapture) Do(req *http.Request, proxy string, _ int64, _ int) (*http.Response, error) {
	return u.capture(req, proxy, nil)
}

func (u *antigravityIdentityCapture) DoWithTLS(req *http.Request, proxy string, _ int64, _ int, profile *tlsfingerprint.Profile) (*http.Response, error) {
	return u.capture(req, proxy, profile)
}

func TestAntigravityIdentityAllProtocolsAndTLS(t *testing.T) {
	for _, protocol := range []string{"messages", "responses", "chat", "gemini"} {
		t.Run(protocol, func(t *testing.T) {
			upstream := &antigravityIdentityCapture{}
			svc := newAntigravityCompatService(config.GatewayConfig{}, upstream)
			account := antigravityIdentityAccount()
			for i := 0; i < 2; i++ {
				body := []byte(`{"model":"gemini-3.1-pro-high","max_tokens":64,"metadata":{"session_id":"one-conversation"},"messages":[{"role":"user","content":"hello"}]}`)
				if protocol == "responses" {
					body = []byte(`{"model":"gemini-3.1-pro-high","metadata":{"session_id":"one-conversation"},"input":"hello"}`)
				} else if protocol == "gemini" {
					body = []byte(`{"sessionId":"one-conversation","contents":[{"role":"user","parts":[{"text":"hello"}]}]}`)
				}
				c, _ := newAntigravityCompatContext(http.MethodPost, "/", body)
				c.Set("api_key", &APIKey{ID: 24})
				c.Request.Header.Set("X-Forwarded-For", "192.0.2.5")
				c.Request.Header.Set("X-Codex-Installation-Id", "must-not-leak")
				var err error
				switch protocol {
				case "messages":
					_, err = svc.Forward(context.Background(), c, account, body, false)
				case "responses":
					_, err = svc.ForwardAsResponses(context.Background(), c, account, body, nil)
				case "chat":
					_, err = svc.ForwardAsChatCompletions(context.Background(), c, account, body, nil)
				case "gemini":
					_, err = svc.ForwardGemini(context.Background(), c, account, "gemini-3.1-pro-high", "generateContent", false, body, false)
				}
				require.NoError(t, err)
			}
			require.Len(t, upstream.bodies, 2)
			require.Equal(t, gjson.GetBytes(upstream.bodies[0], "request.sessionId").String(), gjson.GetBytes(upstream.bodies[1], "request.sessionId").String())
			require.NotEqual(t, gjson.GetBytes(upstream.bodies[0], "requestId").String(), gjson.GetBytes(upstream.bodies[1], "requestId").String())
			for i, req := range upstream.requests {
				require.NotNil(t, upstream.profiles[i])
				require.Equal(t, "Bearer fresh-oauth-token", req.Header.Get("Authorization"))
				require.Empty(t, req.Header.Get("X-Forwarded-For"))
				require.Empty(t, req.Header.Get("X-Codex-Installation-Id"))
				require.Equal(t, "text/event-stream", req.Header.Get("Accept"))
			}
		})
	}
}

func TestAntigravityIdentityConcurrentRequests(t *testing.T) {
	const count = 200
	ids := make(chan string, count)
	var wg sync.WaitGroup
	for i := 0; i < count; i++ {
		wg.Add(1)
		go func(key int64) {
			defer wg.Done()
			ids <- antigravityScopedSession(7, key, antigravityRequestIdentity{session: "shared-project"}, true)
		}(int64(i + 1))
	}
	wg.Wait()
	close(ids)
	seen := map[string]bool{}
	for id := range ids {
		require.False(t, seen[id], "caller isolation")
		seen[id] = true
	}
	require.Len(t, seen, count)
}

func TestAntigravityIdentityRetriesAndAccountSwitch(t *testing.T) {
	account := antigravityIdentityAccount()
	c, _ := newAntigravityCompatContext(http.MethodPost, "/v1/messages", nil)
	c.Set("api_key", &APIKey{ID: 8})
	stageAntigravityRequestIdentity(c, account, []byte(`{"metadata":{"session_id":"project"}}`))
	body := []byte(`{"project":"p","model":"m","request":{"contents":[]}}`)
	svc := &AntigravityGatewayService{}
	request := func(a *Account) (string, string) {
		req, err := svc.newAntigravityAPIRequest(context.Background(), c, a, "https://example.invalid", "streamGenerateContent", "test-token", body)
		require.NoError(t, err)
		payload, err := readUpstreamRequestBody(req)
		require.NoError(t, err)
		_ = req.Body.Close()
		return gjson.GetBytes(payload, "request.sessionId").String(), gjson.GetBytes(payload, "requestId").String()
	}
	firstSession, firstRequest := request(account)
	secondSession, secondRequest := request(account)
	require.Equal(t, firstSession, secondSession)
	require.NotEqual(t, firstRequest, secondRequest)
	other := *account
	other.ID++
	otherSession, _ := request(&other)
	require.NotEqual(t, firstSession, otherSession)
	backSession, _ := request(account)
	require.Equal(t, firstSession, backSession)
	upstream := &antigravityIdentityCapture{}
	req, err := svc.newAntigravityAPIRequest(context.Background(), c, account, "https://example.invalid", "generateContent", "test-token", body)
	require.NoError(t, err)
	resp, err := svc.doAntigravityRequest(upstream, req, "socks5://proxy.internal:1080", account)
	require.NoError(t, err)
	_ = resp.Body.Close()
	require.Equal(t, []string{"socks5://proxy.internal:1080"}, upstream.proxies)
	require.NotNil(t, upstream.profiles[0])
	require.Equal(t, "application/json", upstream.requests[0].Header.Get("Accept"))
}

func TestAntigravityIdentityOptOutKeepsWireBytes(t *testing.T) {
	account := newAntigravityCompatAccount(AccountTypeOAuth)
	body := []byte(`{ "project":"p", "request": { "sessionId":"legacy", "contents": [] } }`)
	req, err := (&AntigravityGatewayService{}).newAntigravityAPIRequest(context.Background(), nil, account,
		"https://example.invalid", "streamGenerateContent", "test-token", body)
	require.NoError(t, err)
	require.Equal(t, "gzip", req.Header.Get("Content-Encoding"))
	got, err := readUpstreamRequestBody(req)
	require.NoError(t, err)
	_ = req.Body.Close()
	require.Equal(t, body, got)
	require.Empty(t, req.Header.Get("Accept"))
}
