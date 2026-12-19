package apicompat

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestChatCompletionsToAnthropicInterleavedTools(t *testing.T) {
	for _, first := range []string{`"name":"first",`, ""} {
		t.Run("initial name="+first, func(t *testing.T) {
			events := collectAnthropicStreamEvents(t, []string{
				`{"choices":[{"delta":{"content":"before"}}]}`,
				`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"a","function":{` + first + `"arguments":"{\"x\":"}}]}}]}`,
				`{"choices":[{"delta":{"tool_calls":[{"index":1,"id":"b","function":{"name":"second","arguments":"{\"y\":"}}]}}]}`,
				`{"choices":[{"delta":{"content":"after"}}]}`,
				`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"name":"first","arguments":"1}"}}]}}]}`,
				`{"choices":[{"delta":{"tool_calls":[{"index":1,"function":{"arguments":"2}"}}]},"finish_reason":"tool_calls"}]}`,
			})
			open, next := false, 0
			for _, e := range events {
				switch e.Type {
				case "content_block_start":
					require.False(t, open)
					require.Equal(t, next, *e.Index)
					open = true
				case "content_block_delta", "content_block_stop":
					require.True(t, open)
					require.Equal(t, next, *e.Index)
					if e.Type == "content_block_stop" {
						next++
						open = false
					}
				case "message_delta":
					require.False(t, open)
					require.Equal(t, "tool_use", e.Delta.StopReason)
				}
			}
			require.Equal(t, 4, next)
			require.Equal(t, "after", events[len(events)-4].Delta.Text)
			require.Equal(t, []assembledToolUse{
				{ID: "a", Name: "first", Input: `{"x":1}`},
				{ID: "b", Name: "second", Input: `{"y":2}`},
			}, assembleToolUseBlocks(events))
		})
	}
}
