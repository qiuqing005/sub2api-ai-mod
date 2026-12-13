package handler

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestClaudeSizeNoticeFallbackKeepsCompactionGuidance(t *testing.T) {
	for _, protocol := range []string{"responses", "messages", "chat/completions"} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream=%t", protocol, stream), func(t *testing.T) {
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/"+protocol, nil)
				if stream {
					c.Header("Content-Type", "text/event-stream")
					_, _ = c.Writer.Write([]byte(": keepalive\n\n"))
				}
				sizeErr := &service.ClaudeRequestSizeError{Kind: "context", Cached: true}
				require.True(t, (&GatewayHandler{}).handleClaudeRequestSizeError(c, sizeErr, stream))
				require.Contains(t, rec.Body.String(), "automatically compact")
				require.Contains(t, rec.Body.String(), "only after compaction succeeds")
				require.Contains(t, rec.Body.String(), "Do not resend the same oversized request")
				require.Contains(t, rec.Body.String(), "context_length_exceeded")
				require.NotContains(t, rec.Body.String(), "response.completed")
				require.Equal(t, sizeErr.Error(), c.GetString(claudeSizeNoticeOpsMessageKey))
			})
		}
	}
}

func TestClaudeSizeNoticeFailureProtocolsAndOpsPrivacy(t *testing.T) {
	for _, protocol := range []string{"responses", "messages", "chat"} {
		for _, stream := range []bool{false, true} {
			for _, upstream := range []int{0, 400, 413} {
				t.Run(fmt.Sprintf("%s/stream=%t/upstream=%d", protocol, stream, upstream), func(t *testing.T) {
					setupOpsErrorLogTestQueue(t, 2)
					ops := service.NewOpsService(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
					router := gin.New()
					router.Use(OpsErrorLoggerMiddleware(ops))
					path := "/v1/" + protocol
					if protocol == "chat" {
						path = "/v1/chat/completions"
					}
					router.POST(path, func(c *gin.Context) {
						if upstream != 0 {
							service.SetOpsUpstreamError(c, upstream, "size facts only", "metadata")
						}
						c.Set("claude_size_notice_result", &service.ClaudeSizeNoticeResult{Text: "PRIVATE_EXCERPT_CANARY Please shorten the tool result.", Protocol: protocol, Stream: stream})
						sizeErr := &service.ClaudeRequestSizeError{Kind: "wire_bytes", LimitBytes: 31_000_000, UpstreamStatus: upstream}
						require.True(t, (&GatewayHandler{}).handleClaudeRequestSizeError(c, sizeErr, false))
					})
					rec := httptest.NewRecorder()
					router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path, nil))
					output := rec.Body.String()
					require.Contains(t, output, "PRIVATE_EXCERPT_CANARY")
					require.Contains(t, output, "This turn failed")
					require.Contains(t, output, "automatically compact")
					require.Contains(t, output, "only after compaction succeeds")
					for _, forbidden := range []string{"response.completed", "message_stop", `"finish_reason":"stop"`, `"type":"tool_use"`, "[DONE]"} {
						require.NotContains(t, output, forbidden)
					}
					if stream {
						require.Equal(t, 200, rec.Code)
						if protocol == "responses" {
							require.Equal(t, 1, strings.Count(output, "event: response.failed\n"))
							require.Contains(t, output, `"status":"incomplete"`)
							done := strings.Index(output, "event: response.output_item.done\n")
							require.GreaterOrEqual(t, done, 0)
							require.Less(t, done, strings.Index(output, "event: response.failed\n"), "finish the visible notice item before failing the turn")
						}
						for _, line := range strings.Split(output, "\n") {
							if strings.HasPrefix(line, "data:") {
								require.True(t, json.Valid([]byte(strings.TrimSpace(line[5:]))))
							}
						}
					} else {
						require.Equal(t, 413, rec.Code)
						require.True(t, json.Valid(rec.Body.Bytes()))
					}
					require.EqualValues(t, 1, OpsErrorLogQueueLength())
					job := <-opsErrorLogQueue
					persisted, err := json.Marshal(job.entry)
					require.NoError(t, err)
					require.NotContains(t, string(persisted), "PRIVATE_EXCERPT_CANARY")
					require.Equal(t, 413, job.entry.StatusCode)
					if upstream != 0 {
						require.Equal(t, upstream, *job.entry.UpstreamStatusCode)
					} else {
						require.Nil(t, job.entry.UpstreamStatusCode)
					}
				})
			}
		}
	}
}
