//go:build unit

package service

import (
	"context"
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

type diagnostic413Upstream struct {
	calls int
	host  string
}

func (u *diagnostic413Upstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	u.calls++
	u.host = req.URL.Host
	_, err := io.Copy(io.Discard, req.Body)
	if err != nil {
		return nil, err
	}
	return &http.Response{
		StatusCode: http.StatusRequestEntityTooLarge,
		Header:     http.Header{"X-Request-Id": []string{"upstream-413-fixture"}},
		Body:       io.NopCloser(strings.NewReader(`{"type":"error","error":{"type":"request_too_large","message":"Request exceeds the maximum size"}}`)),
	}, nil
}

func (u *diagnostic413Upstream) DoWithTLS(req *http.Request, proxy string, accountID int64, concurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxy, accountID, concurrency)
}

func TestResponses413PreservesUpstreamAttribution(t *testing.T) {
	body := []byte(`{"model":"claude-opus-5-5","input":"small diagnostic fixture","stream":true}`)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(string(body)))
	account := &Account{ID: 50, Platform: PlatformAnthropic, Type: AccountTypeOAuth, Concurrency: 10,
		Credentials: map[string]any{"access_token": "fixture-not-a-real-token"}}
	upstream := &diagnostic413Upstream{}
	svc := &GatewayService{cfg: &config.Config{}, httpUpstream: upstream}
	result, err := svc.ForwardAsResponses(context.Background(), c, account, body, nil)
	require.Nil(t, result)
	var sizeErr *ClaudeRequestSizeError
	require.ErrorAs(t, err, &sizeErr)
	require.Equal(t, 1, upstream.calls, "the request must have reached the HTTP upstream")
	require.Equal(t, "api.anthropic.com", upstream.host)
	require.Empty(t, rec.Body.String(), "handler owns protocol-specific terminal errors")
	status, hasStatus := c.Get(OpsUpstreamStatusCodeKey)
	require.True(t, hasStatus)
	require.Equal(t, 413, status)
	events, hasErrors := c.Get(OpsUpstreamErrorsKey)
	require.True(t, hasErrors)
	attempts := events.([]*OpsUpstreamErrorEvent)
	require.Len(t, attempts, 1)
	require.Equal(t, "upstream-413-fixture", attempts[0].UpstreamRequestID)
	require.Equal(t, "request_size", attempts[0].Kind)
	require.NotContains(t, err.Error(), "not sent upstream")
}
