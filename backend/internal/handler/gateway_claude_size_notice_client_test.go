package handler

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// Opt-in real client verification: the CLI uses synthetic credentials and only
// this loopback server. No model, production account or real tool is contacted.
func TestClaudeSizeNoticeCodexClient(t *testing.T) {
	binary := os.Getenv("CLAUDE_NOTICE_CODEX_EXE")
	if binary == "" {
		t.Skip("set CLAUDE_NOTICE_CODEX_EXE for isolated local client verification")
	}
	for _, kind := range []string{"wire_bytes", "context"} {
		t.Run(kind, func(t *testing.T) {
			root := t.TempDir()
			home := filepath.Join(root, "codex-home")
			require.NoError(t, os.Mkdir(home, 0700))
			var failedCalls, successCalls, compactCalls atomic.Int32
			router := gin.New()
			router.POST("/v1/responses", func(c *gin.Context) {
				body, _ := io.ReadAll(io.LimitReader(c.Request.Body, 2*1024*1024))
				input := gjson.GetBytes(body, "input").Array()
				short := len(input) > 0 && strings.Contains(input[len(input)-1].Raw, "shortened-fixture")
				if short {
					successCalls.Add(1)
					c.Header("Content-Type", "text/event-stream")
					fmt.Fprint(c.Writer, "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_ok\",\"object\":\"response\",\"status\":\"in_progress\",\"output\":[]}}\n\n")
					fmt.Fprint(c.Writer, "event: response.output_item.done\ndata: {\"type\":\"response.output_item.done\",\"output_index\":0,\"item\":{\"id\":\"msg_ok\",\"type\":\"message\",\"role\":\"assistant\",\"status\":\"completed\",\"content\":[{\"type\":\"output_text\",\"text\":\"SHORTENED_REQUEST_OK\"}]}}\n\n")
					fmt.Fprint(c.Writer, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_ok\",\"object\":\"response\",\"status\":\"completed\",\"output\":[],\"usage\":{\"input_tokens\":10,\"output_tokens\":4,\"total_tokens\":14}}}\n\n")
					c.Writer.Flush()
					return
				}
				attempt := failedCalls.Add(1)
				if attempt > 5 {
					c.JSON(400, gin.H{"error": gin.H{"message": "fixture retry cap", "code": "invalid_request_error"}})
					return
				}
				if attempt == 1 {
					c.Set("claude_size_notice_result", &service.ClaudeSizeNoticeResult{Protocol: "responses", Stream: true, Text: "SIZE_NOTICE_VISIBLE Please shorten the tool result before trying again."})
				}
				(&GatewayHandler{}).handleClaudeRequestSizeError(c, &service.ClaudeRequestSizeError{Kind: kind, UpstreamStatus: 400, Cached: attempt > 1}, false)
			})
			router.POST("/v1/responses/compact", func(c *gin.Context) {
				compactCalls.Add(1)
				c.JSON(413, gin.H{"error": gin.H{"code": "request_too_large", "message": "No compatible compaction result is available in this fixture."}})
			})
			server := httptest.NewServer(router)
			defer server.Close()
			config := []string{
				"model_provider=\"notice_fixture\"",
				"model_providers.notice_fixture.name=\"LocalFixture\"",
				"model_providers.notice_fixture.base_url=\"" + server.URL + "/v1\"",
				"model_providers.notice_fixture.wire_api=\"responses\"",
				"model_providers.notice_fixture.env_key=\"NOTICE_FIXTURE_KEY\"",
				"model_providers.notice_fixture.stream_max_retries=1",
				"model_providers.notice_fixture.request_max_retries=0",
				"project_doc_max_bytes=0", "web_search=\"disabled\"",
			}
			run := func(resume, prompt string) ([]byte, error) {
				ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
				defer cancel()
				args := []string{"exec", "--ignore-user-config", "--ignore-rules", "--skip-git-repo-check", "--json", "-m", "claude-sonnet-4-5"}
				for _, setting := range config {
					args = append(args, "-c", setting)
				}
				if resume == "" {
					args = append(args, "-C", root, "-s", "read-only", prompt)
				} else {
					args = append(args, "resume", resume, prompt)
				}
				cmd := exec.CommandContext(ctx, binary, args...)
				cmd.Dir = root
				for _, entry := range os.Environ() {
					if !strings.HasPrefix(strings.ToUpper(entry), "CODEX_HOME=") && !strings.HasPrefix(strings.ToUpper(entry), "NOTICE_FIXTURE_KEY=") {
						cmd.Env = append(cmd.Env, entry)
					}
				}
				cmd.Env = append(cmd.Env, "CODEX_HOME="+home, "NOTICE_FIXTURE_KEY=local-synthetic-not-a-secret")
				return cmd.CombinedOutput()
			}
			output, err := run("", "notice-fixture: explain the rejected request only; do not execute tools.")
			require.Error(t, err, "oversized task must remain failed")
			require.Contains(t, string(output), "SIZE_NOTICE_VISIBLE", string(output))
			require.Contains(t, string(output), `"type":"turn.failed"`, string(output))
			require.NotContains(t, string(output), `"type":"turn.completed"`)
			var thread string
			scanner := bufio.NewScanner(bytes.NewReader(output))
			scanner.Buffer(make([]byte, 4096), 2*1024*1024)
			for scanner.Scan() {
				var event map[string]any
				if json.Unmarshal(scanner.Bytes(), &event) == nil && event["type"] == "thread.started" {
					thread, _ = event["thread_id"].(string)
				}
			}
			require.NotEmpty(t, thread, string(output))
			t.Logf("%s: visible failed notice, requests=%d compact=%d", kind, failedCalls.Load(), compactCalls.Load())
			output, err = run(thread, "shortened-fixture")
			if kind == "context" {
				// Codex remembers that its context is full and first sends an inline
				// compaction request. This fixture deliberately rejects it. A warning
				// must never be accepted as a successful compaction summary.
				require.Error(t, err, string(output))
				require.Contains(t, string(output), "Failed to run pre-sampling compact", string(output))
				require.NotContains(t, string(output), `"type":"turn.completed"`)
				require.Zero(t, successCalls.Load())
				t.Logf("%s: same-session inline compaction remained a failure; no fabricated summary", kind)
				// Actually reduce the context by starting a fresh short conversation.
				output, err = run("", "shortened-fixture")
			}
			require.NoError(t, err, string(output))
			require.Contains(t, string(output), "SHORTENED_REQUEST_OK", string(output))
			require.Contains(t, string(output), `"type":"turn.completed"`)
			require.EqualValues(t, 1, successCalls.Load())
		})
	}
}
