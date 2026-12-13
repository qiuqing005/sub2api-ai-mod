//go:build unit

package service

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type claudeGzipFixtureUpstream struct {
	calls        int
	encoding     string
	decodedBytes int
	effort       string
}

func (u *claudeGzipFixtureUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	u.calls++
	u.encoding = req.Header.Get("Content-Encoding")
	if u.encoding != "gzip" {
		return nil, fmt.Errorf("fixture expected gzip")
	}
	reader, err := gzip.NewReader(req.Body)
	if err != nil {
		return nil, err
	}
	body, err := io.ReadAll(reader)
	_ = reader.Close()
	_ = req.Body.Close()
	if err != nil {
		return nil, err
	}
	if !json.Valid(body) {
		return nil, fmt.Errorf("fixture received invalid decoded JSON")
	}
	u.decodedBytes = len(body)
	u.effort = gjson.GetBytes(body, "output_config.effort").String()
	payload := "event: message_start\ndata: " + `{"type":"message_start","message":{"id":"msg_gzip_fixture","type":"message","role":"assistant","model":"claude-opus-5-5","content":[],"usage":{"input_tokens":10,"output_tokens":0}}}` + "\n\n" +
		"event: content_block_start\ndata: " + `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}` + "\n\n" +
		"event: content_block_delta\ndata: " + `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"gzip fixture reply"}}` + "\n\n" +
		"event: content_block_stop\ndata: " + `{"type":"content_block_stop","index":0}` + "\n\n" +
		"event: message_delta\ndata: " + `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":4}}` + "\n\n" +
		"event: message_stop\ndata: " + `{"type":"message_stop"}` + "\n\n"
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(payload))}, nil
}

func (u *claudeGzipFixtureUpstream) DoWithTLS(req *http.Request, proxy string, id int64, concurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxy, id, concurrency)
}

func TestClaudeCompressionForwardLargeText(t *testing.T) {
	input := strings.Repeat("A", 40_000_000)
	for _, protocol := range []string{"responses", "chat/completions", "messages", "passthrough"} {
		t.Run(protocol, func(t *testing.T) {
			path := "/v1/" + protocol
			value := map[string]any{"model": "claude-opus-5-5", "stream": true}
			if path == "/v1/responses" {
				value["input"] = input
				value["reasoning"] = map[string]any{"effort": "xhigh"}
			} else {
				value["messages"] = []map[string]any{{"role": "user", "content": input}}
				value["reasoning_effort"] = "xhigh"
			}
			body, err := json.Marshal(value)
			require.NoError(t, err)
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, path, nil)
			upstream := &claudeGzipFixtureUpstream{}
			svc := &GatewayService{cfg: &config.Config{}, httpUpstream: upstream}
			account := &Account{ID: 50, Platform: PlatformAnthropic, Type: AccountTypeAPIKey,
				Credentials: map[string]any{"api_key": "fixture-not-a-real-key"}}
			if protocol == "passthrough" {
				account.Extra = map[string]any{"anthropic_passthrough": true}
				c.Request.URL.Path = "/v1/messages"
			}
			var result *ForwardResult
			if path == "/v1/responses" {
				result, err = svc.ForwardAsResponses(context.Background(), c, account, body, nil)
			} else if path == "/v1/chat/completions" {
				result, err = svc.ForwardAsChatCompletions(context.Background(), c, account, body, nil)
			} else {
				parsed, parseErr := ParseGatewayRequest(NewRequestBodyRef(body), PlatformAnthropic)
				require.NoError(t, parseErr)
				result, err = svc.Forward(context.Background(), c, account, parsed)
			}
			require.NoError(t, err)
			require.NotNil(t, result)
			require.Equal(t, 1, upstream.calls)
			require.Equal(t, "gzip", upstream.encoding)
			require.Greater(t, upstream.decodedBytes, 40_000_000)
			if protocol == "responses" || protocol == "chat/completions" {
				require.Equal(t, "xhigh", upstream.effort, "compression must preserve reasoning options")
			}
			require.Contains(t, rec.Body.String(), "gzip fixture reply")
			if path == "/v1/responses" {
				require.Contains(t, rec.Body.String(), "response.completed")
			} else if protocol == "chat/completions" {
				require.Contains(t, rec.Body.String(), "[DONE]")
			} else {
				require.Contains(t, rec.Body.String(), "message_stop")
			}
		})
	}
}
