package service

import (
	"net/http"

	"github.com/gin-gonic/gin"
)

func (s *OpenAIGatewayService) SetPluginManager(manager *PluginManager) {
	s.pluginManager = manager
}

// doOpenAIUpstream 只在 OpenAI OAuth 能力绑定已启用时把真实请求交给插件。
// 插件返回标准 http.Response，响应解析、错误映射、SSE 和计费仍由现有核心链处理。
func (s *OpenAIGatewayService) doOpenAIUpstream(request *http.Request, proxyURL string, account *Account, observers ...*gin.Context) (*http.Response, error) {
	// A rejected local binding never reaches the upstream transport.
	if err := requireOpenAIProxyBinding(account, proxyURL); err != nil {
		return nil, err
	}
	var observer *gin.Context
	if len(observers) > 0 {
		observer = observers[0]
	}
	return observeGatewayUpstream(observer, func() (*http.Response, error) {
		return s.sendOpenAIUpstream(request, proxyURL, account)
	})
}

func (s *OpenAIGatewayService) sendOpenAIUpstream(request *http.Request, proxyURL string, account *Account) (*http.Response, error) {
	// ChatGPT cookie 回放（openai_codex_cookies.go）：出站前带上该账号罐里的 cookie，拿到响应
	// 后收 Set-Cookie。插件路径与直连路径都经过这里，两条路一致。
	rawURL := ""
	if request != nil && request.URL != nil {
		rawURL = request.URL.String()
	}
	s.codexCookies.Attach(account, rawURL, request.Header)
	send := func(req *http.Request) (*http.Response, error) {
		return s.doOpenAIUpstreamRoundTrip(req, proxyURL, account)
	}
	var resp *http.Response
	var err error
	if limit := openAIUpstreamWaitLimitFor(request, account); limit > 0 {
		resp, err = doWithUpstreamWaitLimit(request, limit, send)
	} else {
		resp, err = send(request)
	}
	if err == nil && resp != nil {
		s.codexCookies.Store(account, rawURL, resp.Header)
	}
	return resp, err
}

func (s *OpenAIGatewayService) doOpenAIUpstreamRoundTrip(request *http.Request, proxyURL string, account *Account) (*http.Response, error) {
	// Explicit account TLS profiles must reach the transport, including with cookies.
	if s.pluginManager != nil && !account.IsTLSFingerprintEnabled() {
		response, handled, err := s.pluginManager.RoundTripOpenAIOAuth(request.Context(), request, proxyURL, account)
		if handled {
			return response, err
		}
	}
	// Compress only what goes over the wire, after every step that reads or
	// rewrites the body (including plugins) has run.
	if err := applyCodexRequestCompression(request, account); err != nil {
		return nil, err
	}
	if profile := s.resolveTLSProfile(account); profile != nil {
		return s.httpUpstream.DoWithTLS(request, proxyURL, account.ID, account.Concurrency, profile)
	}
	return s.httpUpstream.Do(request, proxyURL, account.ID, account.Concurrency)
}

// doOpenAIAccountTestUpstream 让 OpenAI OAuth 账号测试与真实转发使用同一插件路径。
// API Key 和未命中插件的账号保持各自原有的 HTTPUpstream 行为。
func (s *AccountTestService) doOpenAIAccountTestUpstream(
	request *http.Request,
	proxyURL string,
	account *Account,
	useTLSFallback bool,
) (*http.Response, error) {
	if err := requireOpenAIProxyBinding(account, proxyURL); err != nil {
		return nil, err
	}
	if s.pluginManager != nil && !account.IsTLSFingerprintEnabled() {
		response, handled, err := s.pluginManager.RoundTripOpenAIOAuth(request.Context(), request, proxyURL, account)
		if handled {
			return response, err
		}
	}
	if useTLSFallback || account.IsTLSFingerprintEnabled() {
		return s.httpUpstream.DoWithTLS(
			request,
			proxyURL,
			account.ID,
			account.Concurrency,
			s.tlsFPProfileService.ResolveTLSProfile(account),
		)
	}
	return s.httpUpstream.Do(request, proxyURL, account.ID, account.Concurrency)
}
