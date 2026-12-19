package apicompat

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCCAnthropicIndexlessTools(t *testing.T) {
	const first = `{"id":"call_a","function":{"name":"lookup","arguments":"{\"x\":"}}`
	const second = `{"id":"call_b","function":{"name":"lookup","arguments":"{\"y\":"}}`
	for _, tc := range []struct {
		name   string
		deltas []string
		want   []assembledToolUse
	}{
		{"whole calls", []string{
			`{"id":"call_a","function":{"name":"lookup","arguments":"{\"x\":1}"}}`,
			`{"id":"call_b","function":{"name":"lookup","arguments":"{\"y\":2}"}}`,
		}, []assembledToolUse{{"call_a", "lookup", `{"x":1}`}, {"call_b", "lookup", `{"y":2}`}}},
		{"same chunk then interleaved IDs", []string{
			first + "," + second,
			`{"id":"call_a","function":{"arguments":"1}"}}`,
			`{"id":"call_b","function":{"arguments":"2}"}}`,
		}, []assembledToolUse{{"call_a", "lookup", `{"x":1}`}, {"call_b", "lookup", `{"y":2}`}}},
		{"single anonymous continuation", []string{
			first, `{"function":{"arguments":"1"}}`, `{"id":"call_a","function":{"arguments":"}"}}`,
		}, []assembledToolUse{{"call_a", "lookup", `{"x":1}`}}},
		{"sparse index then implicit slot", []string{
			`{"index":1,"id":"call_a","function":{"name":"lookup","arguments":"{\"x\":"}}`,
			second, `{"index":1,"function":{"arguments":"1}"}}`, `{"id":"call_b","function":{"arguments":"2}"}}`,
		}, []assembledToolUse{{"call_a", "lookup", `{"x":1}`}, {"call_b", "lookup", `{"y":2}`}}},
		{"late ID before announcement", []string{
			`{"index":3,"function":{"arguments":"{\"x\":"}}`,
			`{"index":3,"id":"call_a","function":{"name":"lookup"}}`, `{"id":"call_a","function":{"arguments":"1}"}}`,
		}, []assembledToolUse{{"call_a", "lookup", `{"x":1}`}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var chunks []string
			for _, delta := range tc.deltas {
				chunks = append(chunks, `{"choices":[{"delta":{"tool_calls":[`+delta+`]}}]}`)
			}
			events := collectAnthropicStreamEvents(t, chunks)
			require.Equal(t, tc.want, assembleToolUseBlocks(events))
			require.Equal(t, "message_stop", events[len(events)-1].Type)
		})
	}
}

func TestCCAnthropicRejectsUnsafeToolStream(t *testing.T) {
	for _, tc := range []struct {
		name   string
		deltas []string
	}{
		{"anonymous parallel continuation", []string{
			`{"id":"a","function":{"name":"f"}},{"id":"b","function":{"name":"f"}}`,
			`{"function":{"arguments":"{}"}}`,
		}},
		{"conflicting ID", []string{
			`{"index":0,"id":"a","function":{"name":"f"}}`, `{"index":0,"id":"b","function":{"arguments":"{}"}}`,
		}},
		{"conflicting index", []string{
			`{"index":0,"id":"a","function":{"name":"f"}}`, `{"index":1,"id":"a","function":{"arguments":"{}"}}`,
		}},
		{"negative index", []string{`{"index":-1,"id":"a","function":{"name":"f"}}`}},
		{"unknown ID after anonymous call", []string{
			`{"function":{"name":"f"}}`, `{"id":"a","function":{"name":"f","arguments":"{}"}}`,
		}},
		{"late ID after announcement", []string{
			`{"index":0,"function":{"name":"f"}}`, `{"index":0,"id":"a","function":{"arguments":"{}"}}`,
		}},
		{"conflicting name", []string{
			`{"id":"a","function":{"name":"f"}}`, `{"id":"a","function":{"name":"g","arguments":"{}"}}`,
		}},
		{"invalid active arguments", []string{`{"id":"a","function":{"name":"f","arguments":"{"}}`}},
		{"invalid queued arguments", []string{
			`{"id":"a","function":{"name":"f","arguments":"{}"}}`,
			`{"id":"b","function":{"name":"g","arguments":"{}{}"}}`,
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := NewChatCompletionsToAnthropicStreamState("m")
			for _, delta := range tc.deltas {
				var chunk ChatCompletionsChunk
				require.NoError(t, json.Unmarshal([]byte(`{"choices":[{"delta":{"tool_calls":[`+delta+`]}}]}`), &chunk))
				ChatCompletionsChunkToAnthropicEvents(&chunk, state)
			}
			require.Empty(t, FinalizeChatCompletionsAnthropicStream(state))
			require.Error(t, state.Err)
			require.False(t, state.MessageStopSent)
			require.Nil(t, state.activeTool)
			require.Nil(t, state.pending)
			require.Nil(t, state.tools)
			require.Nil(t, state.guard.tools)
			require.Empty(t, ChatCompletionsChunkToAnthropicEvents(&ChatCompletionsChunk{}, state))
			require.Empty(t, FinalizeChatCompletionsAnthropicStream(state))
		})
	}
}

func TestCCAnthropicCumulativeBytes(t *testing.T) {
	state := NewChatCompletionsToAnthropicStreamState("m")
	ChatCompletionsChunkToAnthropicEvents(streamAccumulationChatToolChunk(0, "f", "{}"), state)
	part := strings.Repeat("x", 3<<20)
	ChatCompletionsChunkToAnthropicEvents(&ChatCompletionsChunk{Choices: []ChatChunkChoice{
		{Delta: ChatDelta{Content: &part, ReasoningContent: &part}},
	}}, state)
	ChatCompletionsChunkToAnthropicEvents(streamAccumulationChatToolChunk(1, "g", `{"value":"`+part+`"}`), state)
	require.ErrorIs(t, state.Err, errChatStreamBytes)
	require.Empty(t, FinalizeChatCompletionsAnthropicStream(state))
	require.False(t, state.MessageStopSent)
}

func TestCCAnthropicBufferBoundaries(t *testing.T) {
	for _, overflow := range []bool{false, true} {
		count := 0
		if overflow {
			count = 1
		}
		check := func(state *ChatCompletionsToAnthropicStreamState, cause error) {
			t.Helper()
			if overflow {
				require.ErrorIs(t, state.Err, cause)
				require.Empty(t, FinalizeChatCompletionsAnthropicStream(state))
				require.Nil(t, state.pending)
				require.Nil(t, state.activeTool)
				return
			}
			require.NoError(t, state.Err)
			events := FinalizeChatCompletionsAnthropicStream(state)
			require.NoError(t, state.Err)
			require.Equal(t, "message_stop", events[len(events)-1].Type)
		}
		state := NewChatCompletionsToAnthropicStreamState("m")
		ChatCompletionsChunkToAnthropicEvents(streamAccumulationChatToolChunk(0, "f", "{"), state)
		padding := strings.Repeat(" ", maxChatStreamBytes-len("call_0f{}")+count)
		ChatCompletionsChunkToAnthropicEvents(streamAccumulationChatToolChunk(0, "", padding), state)
		require.NoError(t, state.Err)
		ChatCompletionsChunkToAnthropicEvents(streamAccumulationChatToolChunk(0, "", "}"), state)
		check(state, errChatStreamBytes)

		state = NewChatCompletionsToAnthropicStreamState("m")
		ChatCompletionsChunkToAnthropicEvents(streamAccumulationChatToolChunk(0, "f", "{}"), state)
		text := "x"
		for i := 1; i < maxChatStreamBlocks+count; i++ {
			delta := ChatDelta{Content: &text}
			if i%2 == 0 {
				delta = ChatDelta{Reasoning: &text}
			}
			ChatCompletionsChunkToAnthropicEvents(&ChatCompletionsChunk{Choices: []ChatChunkChoice{{Delta: delta}}}, state)
		}
		check(state, errChatStreamBlocks)

		state = NewChatCompletionsToAnthropicStreamState("m")
		for i := 0; i < maxChatStreamTools+count; i++ {
			ChatCompletionsChunkToAnthropicEvents(streamAccumulationChatToolChunk(i, "", ""), state)
		}
		check(state, errChatStreamTools)
	}
}
