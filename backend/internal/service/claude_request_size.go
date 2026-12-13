package service

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

var claudeTextSizePattern = regexp.MustCompile(`(?i)^too many total text bytes:\s*(\d+)\s*>\s*(\d+)\s*$`)

// Match only explicit request/context size errors, not token budget options,
// overloads, output truncation, or a quoted prompt fragment elsewhere in a body.
func classifyClaudeUpstreamSizeError(status int, body []byte) *ClaudeRequestSizeError {
	if status == http.StatusRequestEntityTooLarge {
		return &ClaudeRequestSizeError{Kind: "wire_bytes", UpstreamStatus: status}
	}
	if status != http.StatusBadRequest || !gjson.ValidBytes(body) {
		return nil
	}
	code := gjson.GetBytes(body, "error.code").String()
	typ := gjson.GetBytes(body, "error.type").String()
	msg := strings.ToLower(strings.TrimSpace(gjson.GetBytes(body, "error.message").String()))
	if parts := claudeTextSizePattern.FindStringSubmatch(msg); len(parts) == 3 {
		actual, errActual := strconv.ParseInt(parts[1], 10, 64)
		limit, errLimit := strconv.ParseInt(parts[2], 10, 64)
		if errActual == nil && errLimit == nil && actual > limit && limit > 0 {
			return &ClaudeRequestSizeError{Kind: "text_bytes", TextBytesAtLeast: actual, LimitBytes: limit, UpstreamStatus: status}
		}
	}
	if code == "context_length_exceeded" || typ == "context_length_exceeded" ||
		strings.HasPrefix(msg, "prompt is too long:") || strings.HasPrefix(msg, "input is too long:") {
		return &ClaudeRequestSizeError{Kind: "context", UpstreamStatus: status}
	}
	if code == "request_too_large" || typ == "request_too_large" ||
		msg == "request exceeds the maximum size" || msg == "request body too large" {
		return &ClaudeRequestSizeError{Kind: "wire_bytes", UpstreamStatus: status}
	}
	return nil
}

// Must run immediately after each transport response, before rectification,
// retries, or account-health policies. Unclassified response bytes are restored.
func (s *GatewayService) checkClaudeUpstreamSizeError(c *gin.Context, account *Account, resp *http.Response, req *http.Request, decoded []byte) error {
	if account == nil || account.Platform != PlatformAnthropic || resp == nil ||
		(resp.StatusCode != http.StatusBadRequest && resp.StatusCode != http.StatusRequestEntityTooLarge) ||
		!strings.HasPrefix(gjson.GetBytes(decoded, "model").String(), "claude-") {
		return nil
	}
	original := resp.Body
	body, readErr := s.readUpstreamErrorBody(resp)
	if original != nil {
		resp.Body = &struct {
			io.Reader
			io.Closer
		}{io.MultiReader(bytes.NewReader(body), original), original}
	}
	if readErr != nil && resp.StatusCode != http.StatusRequestEntityTooLarge {
		return nil
	}
	sizeErr := classifyClaudeUpstreamSizeError(resp.StatusCode, body)
	if sizeErr == nil {
		return nil
	}
	if resp.Body != nil {
		_ = resp.Body.Close()
	}
	sizeErr.RawBytes = int64(len(decoded))
	url := ""
	if req != nil {
		if req.ContentLength > 0 {
			sizeErr.WireBytesAtLeast = req.ContentLength
		}
		if req.URL != nil {
			url = safeUpstreamURL(req.URL.String())
		}
	}
	requestID := resp.Header.Get("request-id")
	if requestID == "" {
		requestID = resp.Header.Get("x-request-id")
	}
	// Only metadata is stored: upstream errors may themselves quote user content.
	detail := fmt.Sprintf("raw_bytes=%d wire_bytes=%d text_bytes_at_least=%d limit_bytes=%d reason=%s",
		sizeErr.RawBytes, sizeErr.WireBytesAtLeast, sizeErr.TextBytesAtLeast, sizeErr.LimitBytes, sizeErr.Kind)
	setOpsUpstreamError(c, resp.StatusCode, sizeErr.Error(), detail)
	appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
		Platform: account.Platform, AccountID: account.ID, AccountName: account.Name,
		ProxyID: opsUpstreamProxyID(account), ProxyName: opsUpstreamProxyName(account),
		UpstreamStatusCode: resp.StatusCode, UpstreamRequestID: requestID, UpstreamURL: url,
		Kind: "request_size", Stage: "request", Scope: "request", Reason: sizeErr.ClientCode(),
		Message: sizeErr.Error(), Detail: detail,
	})
	return sizeErr
}
