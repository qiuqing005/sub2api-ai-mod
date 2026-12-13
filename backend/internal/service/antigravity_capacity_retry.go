package service

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strconv"
	"time"
)

func antigravityCapacityKey(accountID int64, model string) string {
	return strconv.FormatInt(accountID, 10) + ":" + model
}

// Bound capacity recovery through headers/error-body reads, then remove the
// timer before consuming a successful stream. Its body owns context cleanup.
func (s *AntigravityGatewayService) sendAntigravitySmartRetry(p antigravityRetryLoopParams, baseURL string, deadline time.Time) (*http.Response, error) {
	ctx := p.ctx
	var guard *openAIFirstOutputHeaderGuard
	if !deadline.IsZero() {
		ctx, guard = newOpenAIFirstOutputHeaderGuard(ctx, func() {}, deadline)
	}
	req, err := s.newAntigravityAPIRequest(ctx, p.c, p.account, baseURL, p.action, p.accessToken, p.body)
	if err != nil {
		if guard != nil {
			guard.close()
		}
		return nil, err
	}
	resp, err := s.doAntigravityRequest(p.httpUpstream, req, p.proxyURL, p.account, p.c)
	if guard == nil {
		return resp, err
	}
	if err == nil && resp != nil && resp.StatusCode >= 400 && resp.Body != nil {
		var body []byte
		body, err = io.ReadAll(io.LimitReader(resp.Body, 8<<10))
		_ = resp.Body.Close()
		resp.Body = io.NopCloser(bytes.NewReader(body))
	}
	expired := guard.stopHeaderWait()
	if expired || err != nil || resp == nil {
		guard.close()
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		if expired {
			return nil, context.DeadlineExceeded
		}
		return nil, err
	}
	if resp.StatusCode >= 400 || resp.Body == nil {
		guard.close()
	} else {
		resp.Body = &openAIRequestContextReadCloser{ReadCloser: resp.Body, cleanup: guard.close}
	}
	return resp, nil
}
