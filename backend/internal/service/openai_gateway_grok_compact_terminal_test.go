//go:build unit

package service

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestGrokCompactTerminal(t *testing.T) {
	const output = `"output":[{"type":"reasoning","encrypted_content":"fixture"},{"type":"message","content":[{"text":"summary"}]}],"usage":{"input_tokens":20,"output_tokens":3,"total_tokens":23}`
	const partial = `{"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},` + output + `}`
	const complete = `{"status":"completed",` + output + `}`
	const success = `data: {"type":"response.completed","response":` + complete + "}\n\n"
	for _, invalid := range []string{partial, `{"status":"failed",` + output + `}`, `{"error":{"message":"failed"},` + output + `}`} {
		got, err := convertGrokResponseToOpenAICompact([]byte(invalid))
		require.Error(t, err)
		require.Empty(t, got)
	}
	for _, tc := range []struct {
		name, event, body string
		stream, beat, ok  bool
	}{
		{"JSON", "", partial, false, false, false},
		{"JSON before heartbeat", "", partial, true, false, false},
		{"JSON after heartbeat", "", partial, true, true, false},
		{"incomplete event", "response.incomplete", `{` + output + `}`, true, true, false},
		{"incomplete object", "response.done", partial, false, false, false},
		{"truncated SSE", "response.created", complete, true, true, false},
		{"failed then completed", "wire", "data: {\"type\":\"response.failed\"}\n\n" + success, true, true, false},
		{"completed then failed", "wire", success + "data: {\"type\":\"response.failed\"}\n\n", true, true, false},
		{"conflicting completions", "wire", success + strings.Replace(success, "summary", "different", 1), false, false, false},
		{"matching done", "wire", success + strings.Replace(success, "response.completed", "response.done", 1), false, false, true},
		{"complete JSON", "", complete, false, false, true},
		{"complete SSE", "response.completed", complete, true, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, rec := newCompactBridgeTestContext(t, tc.stream)
			if tc.beat {
				stop := StartOpenAICompactSSEKeepalive(c, time.Hour)
				defer stop()
				require.True(t, keepaliveInstance(t, c).beat())
			}
			wire, ct := tc.body, "application/json"
			if tc.event == "wire" {
				ct = "text/event-stream"
			} else if tc.event != "" {
				ct = "text/event-stream"
				wire = `data: {"type":"` + tc.event + `","response":` + tc.body + "}\n\n"
			}
			resp := &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {ct}}, Body: io.NopCloser(strings.NewReader(wire))}
			account := &Account{Platform: PlatformGrok, Type: AccountTypeAPIKey}
			r, err := newCompactBridgeTestService().handleNonStreamingResponse(c.Request.Context(), resp, c, account, "grok", "grok")
			out := rec.Body.String()
			if tc.ok {
				require.NoError(t, err)
				require.Equal(t, 3, r.usage.OutputTokens)
				require.Contains(t, out, `"type":"compaction"`)
				if tc.stream {
					require.Contains(t, out, "event: response.completed")
				}
				return
			}
			require.Error(t, err)
			require.Nil(t, r)
			require.NotContains(t, out, "response.completed")
			require.NotContains(t, out, "response.output_item.done")
			require.NotContains(t, out, "fixture")
			if tc.beat {
				require.Equal(t, 1, strings.Count(out, "event: response.failed"))
			} else {
				require.Equal(t, 502, rec.Code)
				require.True(t, gjson.Get(out, "error").IsObject())
			}
		})
	}
}
