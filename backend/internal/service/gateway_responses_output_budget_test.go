//go:build unit

package service

import (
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

// Honor the final wire budget just like the upstream. The fixture needs more
// than the old 8192-token default to finish its current conversation turn.
type outputBudgetAnthropicUpstream struct {
	lastBody []byte
}

func (u *outputBudgetAnthropicUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	var err error
	u.lastBody, err = io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}
	_ = req.Body.Close()
	limit := int(gjson.GetBytes(u.lastBody, "max_tokens").Int())
	if limit <= 0 {
		return nil, fmt.Errorf("upstream requires positive max_tokens")
	}
	outputTokens, stopReason := 11952, "end_turn"
	if limit < outputTokens {
		outputTokens, stopReason = limit, "max_tokens"
	}
	payload := strings.Join([]string{
		"event: message_start\n" + `data: {"type":"message_start","message":{"id":"msg_budget","type":"message","role":"assistant","model":"claude-opus-5-5","content":[],"usage":{"input_tokens":133053}}}`,
		"event: content_block_start\n" + `data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
		"event: content_block_delta\n" + `data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"continued answer"}}`,
		"event: content_block_stop\n" + `data: {"type":"content_block_stop","index":0}`,
		fmt.Sprintf("event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":%q},\"usage\":{\"output_tokens\":%d}}", stopReason, outputTokens),
		"event: message_stop\n" + `data: {"type":"message_stop"}`,
	}, "\n\n") + "\n\n"
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(payload))}, nil
}

func (u *outputBudgetAnthropicUpstream) DoWithTLS(req *http.Request, proxy string, accountID int64, concurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxy, accountID, concurrency)
}

func TestForwardAsResponses_OutputBudgetContinuedConversation(t *testing.T) {
	for _, accountType := range []string{AccountTypeOAuth, AccountTypeAPIKey} {
		for _, stream := range []bool{true, false} {
			for _, explicitLimit := range []int{0, 8192, 16000} {
				t.Run(fmt.Sprintf("%s/stream=%t/limit=%d", accountType, stream, explicitLimit), func(t *testing.T) {
					model := "claude-opus-5-5"
					account := &Account{
						ID: 501, Platform: PlatformAnthropic, Type: accountType, Concurrency: 1,
						Credentials: map[string]any{"access_token": "fixture-token", "api_key": "fixture-key"},
					}
					if accountType == AccountTypeAPIKey {
						account.Credentials["model_mapping"] = map[string]any{"public-claude": model}
						model = "public-claude"
					}
					request := map[string]any{
						"model": model, "stream": stream, "reasoning": map[string]any{"effort": "high"},
						"input": []map[string]any{
							{"role": "user", "content": "Please write the report."},
							{"role": "assistant", "content": "Here is the first part."},
							{"role": "user", "content": "Continue with the remaining details."},
						},
					}
					if explicitLimit > 0 {
						request["max_output_tokens"] = explicitLimit
					}
					body, err := json.Marshal(request)
					require.NoError(t, err)
					rec := httptest.NewRecorder()
					c, _ := gin.CreateTestContext(rec)
					c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(string(body)))
					upstream := &outputBudgetAnthropicUpstream{}
					svc := &GatewayService{cfg: &config.Config{}, httpUpstream: upstream}
					result, err := svc.ForwardAsResponses(context.Background(), c, account, body, nil)
					require.NoError(t, err)
					require.Equal(t, http.StatusOK, rec.Code)
					require.NotNil(t, result)
					if explicitLimit > 0 {
						require.EqualValues(t, explicitLimit, gjson.GetBytes(upstream.lastBody, "max_tokens").Int())
					} else {
						require.EqualValues(t, 128000, gjson.GetBytes(upstream.lastBody, "max_tokens").Int())
					}
					if explicitLimit == 8192 {
						require.Contains(t, rec.Body.String(), `"reason":"max_output_tokens"`)
						require.Contains(t, rec.Body.String(), `"status":"incomplete"`)
						require.Equal(t, 8192, result.Usage.OutputTokens)
						if stream {
							require.Contains(t, rec.Body.String(), "event: response.incomplete")
							require.NotContains(t, rec.Body.String(), "event: response.completed")
						}
					} else {
						require.NotContains(t, rec.Body.String(), `"reason":"max_output_tokens"`, "omitted limits must not silently truncate a supported long response")
						require.Contains(t, rec.Body.String(), `"status":"completed"`)
						require.Equal(t, 11952, result.Usage.OutputTokens)
						if stream {
							require.Contains(t, rec.Body.String(), "event: response.completed")
						}
					}
				})
			}
		}
	}
}
