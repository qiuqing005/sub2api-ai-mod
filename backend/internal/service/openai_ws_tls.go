package service

import (
	"context"
	"errors"
	"net/http"

	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
)

func dialOpenAIWSWithTLS(ctx context.Context, dialer openAIWSClientDialer, wsURL string, headers http.Header, proxyURL string, accountID int64, profile *tlsfingerprint.Profile) (openAIWSClientConn, int, http.Header, error) {
	if profile == nil {
		return dialer.Dial(ctx, wsURL, headers, proxyURL)
	}
	tlsDialer, ok := dialer.(openAIWSTLSClientDialer)
	if !ok {
		return nil, 0, nil, errors.New("websocket dialer does not support account TLS profiles")
	}
	return tlsDialer.DialWithTLS(ctx, wsURL, headers, proxyURL, accountID, profile)
}

func normalizeOpenAIWSAcquireCompatibility(req openAIWSAcquireRequest) openAIWSHandshakeCompatibilityKey {
	key := normalizeOpenAIWSHandshakeCompatibility(req)
	if req.TLSProfile != nil {
		key.tlsProfile = req.TLSProfile.CacheKey()
		key.tlsProxy = stringsTrim(req.ProxyURL)
		key.tlsTarget = stringsTrim(req.WSURL)
	}
	return key
}
