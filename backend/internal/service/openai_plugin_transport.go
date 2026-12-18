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
		return s.sendOpenAIUpstreamObserved(request, proxyURL, account, observer)
	})
}

func (s *OpenAIGatewayService) sendOpenAIUpstreamObserved(request *http.Request, proxyURL string, account *Account, observer *gin.Context) (*http.Response, error) {
	// ChatGPT cookie 回放（openai_codex_cookies.go）：出站前带上该账号罐里的 cookie，拿到响应
	// 后收 Set-Cookie。插件路径与直连路径都经过这里，两条路一致。
	rawURL := ""
	if request != nil && request.URL != nil {
		rawURL = request.URL.String()
	}
	s.codexCookies.Attach(account, rawURL, request.Header)
	send := func(req *http.Request) (*http.Response, error) {
		resp, err := s.doOpenAIUpstreamRoundTrip(req, proxyURL, account, observer)
		if req != request && req.GetBody == nil {
			// A wait-limit context owns a shallow copy. Never widen replay permissions.
			request.GetBody = nil
		}
		return resp, err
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

func (s *OpenAIGatewayService) doOpenAIUpstreamRoundTrip(request *http.Request, proxyURL string, account *Account, observer *gin.Context) (*http.Response, error) {
	if observer != nil {
		observer.Set(usageIdentityKey, UsageIdentityObservation{})
	}
	// Explicit account TLS profiles must reach the transport, including with cookies.
	if s.pluginManager != nil && !account.IsTLSFingerprintEnabled() {
		response, handled, err := s.pluginManager.RoundTripOpenAIOAuth(request.Context(), request, proxyURL, account)
		if handled {
			return response, err
		}
	}
	// Compress only what goes over the wire, after every step that reads or
	// rewrites the body (including plugins) has run.
	var raw int64
	upload, _ := request.Body.(*openAIStreamUpload)
	var originalSegments *segmentedOpenAIBody
	if upload != nil {
		originalSegments = upload.segments
	}
	if request.Header.Get("Content-Encoding") == "" {
		raw = request.ContentLength
	}
	if err := applyObservedCodexCompression(request, account, observer); err != nil {
		return nil, err
	}
	segmented := originalSegments != nil && !originalSegments.encodeFallback
	observeWire(observer, request, raw, &segmented)
	// Forward inspects this exact request for replay and stream commitment.
	// Keep its identity when installing a per-attempt trace.
	if traced := TraceUsageConnection(observer, request); traced != request {
		*request = *traced
	}
	if nativeBrowserEnabled(account) {
		return s.browserIdentity.doNativeRequest(s.httpUpstream, request, proxyURL, account, account.Concurrency, observer)
	}
	if profile := s.resolveTLSProfile(account); profile != nil {
		observeUsageIdentity(observer, account, request, "account_tls", "")
		return s.httpUpstream.DoWithTLS(request, proxyURL, account.ID, account.Concurrency, profile)
	}
	observeUsageIdentity(observer, account, request, "standard", "")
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
	if nativeBrowserEnabled(account) {
		return s.browserIdentity.doNativeRequest(s.httpUpstream, request, proxyURL, account, account.Concurrency, nil)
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
