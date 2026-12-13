package apicompat

import (
	"encoding/base64"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestNativeSearchCompletedPairIsAtomic(t *testing.T) {
	call := AnthropicContentBlock{Type: "server_tool_use", ID: "srvtoolu_atomic", Name: "web_search", Input: json.RawMessage(`{"query":"fixture"}`)}
	result := AnthropicContentBlock{Type: "web_search_tool_result", ToolUseID: call.ID, Content: json.RawMessage(`[{"type":"web_search_result","url":"https://example.com","encrypted_content":"signed-fixture"}]`)}
	state := NewAnthropicEventToResponsesState()
	index := 0
	AnthropicEventToResponsesEvents(&AnthropicStreamEvent{Type: "message_start", Message: &AnthropicResponse{Model: "claude-opus-5-5"}}, state)
	AnthropicEventToResponsesEvents(&AnthropicStreamEvent{Type: "content_block_start", Index: &index, ContentBlock: &call}, state)
	before := AnthropicEventToResponsesEvents(&AnthropicStreamEvent{Type: "content_block_stop", Index: &index}, state)
	for _, event := range before {
		require.NotEqual(t, "response.output_item.done", event.Type)
	}
	index++
	after := AnthropicEventToResponsesEvents(&AnthropicStreamEvent{Type: "content_block_start", Index: &index, ContentBlock: &result}, state)
	pairs := 0
	for _, event := range after {
		if event.Type == "response.output_item.done" && event.Item.Type == "reasoning" {
			decoded, err := decodeServerToolReplay(event.Item.EncryptedContent)
			require.NoError(t, err)
			require.Equal(t, []AnthropicContentBlock{call, result}, decoded)
			pairs++
		}
	}
	require.Equal(t, 1, pairs)
	for _, blocks := range [][]AnthropicContentBlock{{call}, {result, call}, {call, {Type: "web_search_tool_result", ToolUseID: "wrong", Content: json.RawMessage(`[]`)}}} {
		raw, err := json.Marshal(blocks)
		require.NoError(t, err)
		_, err = decodeServerToolReplay(anthropicServerToolPairEnvelopePrefix + base64.RawStdEncoding.EncodeToString(raw))
		require.Error(t, err)
	}
}

func TestNativeSearchLegacyPairsReuniteWithoutLosingResults(t *testing.T) {
	call := AnthropicContentBlock{Type: "server_tool_use", ID: "srvtoolu_legacy", Name: "web_search", Input: json.RawMessage(`{"query":"fixture"}`)}
	result := AnthropicContentBlock{Type: "web_search_tool_result", ToolUseID: call.ID, Content: json.RawMessage(`{"type":"web_search_tool_result_error","error_code":"unavailable"}`)}
	for _, reversed := range []bool{false, true} {
		first, last := call, result
		if reversed {
			first, last = result, call
		}
		input, err := json.Marshal([]any{
			serverToolReplayItem(first),
			ResponsesInputItem{Role: "user", Content: json.RawMessage(`"Continue"`)},
			serverToolReplayItem(last),
			ResponsesInputItem{Role: "assistant", Content: json.RawMessage(`"Existing answer"`)},
		})
		require.NoError(t, err)
		request, err := ResponsesToAnthropicRequest(&ResponsesRequest{Model: "claude-opus-5-5", Input: input})
		require.NoError(t, err)
		pairs := 0
		for _, message := range request.Messages {
			blocks := parseContentBlocks(message.Content)
			for index, block := range blocks {
				if block.Type == "server_tool_use" {
					require.Greater(t, len(blocks), index+1)
					require.Equal(t, call, block)
					require.Equal(t, result, blocks[index+1])
					pairs++
				}
			}
		}
		require.Equal(t, 1, pairs)
		require.Equal(t, request.Messages, normalizeAnthropicNativeSearchPairing(request.Messages))
	}
}

func TestNativeSearchExplicitPauseRetainsPendingReplay(t *testing.T) {
	state := NewAnthropicEventToResponsesState()
	index := 0
	call := AnthropicContentBlock{Type: "server_tool_use", ID: "srvtoolu_paused", Name: "web_search", Input: json.RawMessage(`{"query":"fixture"}`)}
	AnthropicEventToResponsesEvents(&AnthropicStreamEvent{Type: "message_start", Message: &AnthropicResponse{Model: "claude-opus-5-5"}}, state)
	AnthropicEventToResponsesEvents(&AnthropicStreamEvent{Type: "content_block_start", Index: &index, ContentBlock: &call}, state)
	AnthropicEventToResponsesEvents(&AnthropicStreamEvent{Type: "content_block_stop", Index: &index}, state)
	AnthropicEventToResponsesEvents(&AnthropicStreamEvent{Type: "message_delta", Delta: &AnthropicDelta{StopReason: "pause_turn"}}, state)
	events := AnthropicEventToResponsesEvents(&AnthropicStreamEvent{Type: "message_stop"}, state)
	response := events[len(events)-1].Response
	require.Equal(t, "incomplete", response.Status)
	require.Equal(t, "pause_turn", response.IncompleteDetails.Reason)
	require.Len(t, response.Output, 2)
	input, err := json.Marshal(response.Output)
	require.NoError(t, err)
	request, err := ResponsesToAnthropicRequest(&ResponsesRequest{Model: "claude-opus-5-5", Input: input})
	require.NoError(t, err)
	require.Len(t, request.Messages, 1)
	require.Equal(t, []AnthropicContentBlock{call}, parseContentBlocks(request.Messages[0].Content))
	require.Empty(t, AnthropicEventToResponsesEvents(&AnthropicStreamEvent{Type: "message_stop"}, state))
}

func TestNativeSearchInterruptedReplayDoesNotPoisonNextTurn(t *testing.T) {
	state := NewAnthropicEventToResponsesState()
	index := 0
	call := AnthropicContentBlock{Type: "server_tool_use", ID: "srvtoolu_interrupted", Name: "web_search", Input: json.RawMessage(`{}`)}
	AnthropicEventToResponsesEvents(&AnthropicStreamEvent{Type: "message_start", Message: &AnthropicResponse{Model: "claude-opus-5-5"}}, state)
	AnthropicEventToResponsesEvents(&AnthropicStreamEvent{Type: "content_block_start", Index: &index, ContentBlock: &call}, state)
	AnthropicEventToResponsesEvents(&AnthropicStreamEvent{Type: "content_block_delta", Index: &index, Delta: &AnthropicDelta{Type: "input_json_delta", PartialJSON: `{"query":"fixture"}`}}, state)
	events := AnthropicEventToResponsesEvents(&AnthropicStreamEvent{Type: "content_block_stop", Index: &index}, state)
	// Clients can retain items completed before a failed or interrupted stream.
	var history []any
	for _, event := range events {
		if event.Type == "response.output_item.done" {
			history = append(history, event.Item)
		}
	}
	history = append(history, ResponsesInputItem{Role: "user", Content: json.RawMessage(`"Continue without searching again."`)})
	input, err := json.Marshal(history)
	require.NoError(t, err)
	request, err := ResponsesToAnthropicRequest(&ResponsesRequest{Model: "claude-opus-5-5", Input: input})
	require.NoError(t, err)
	for _, message := range request.Messages {
		for _, block := range parseContentBlocks(message.Content) {
			require.NotEqual(t, "server_tool_use", block.Type, "web_search tool use was found without a corresponding web_search_tool_result block")
		}
	}
}

func TestNativeSearchLegacyOrphanHistoryDoesNotPoisonNextTurn(t *testing.T) {
	call := AnthropicContentBlock{Type: "server_tool_use", ID: "srvtoolu_legacy", Name: "web_search", Input: json.RawMessage(`{"query":"fixture"}`)}
	result := AnthropicContentBlock{Type: "web_search_tool_result", ToolUseID: call.ID, Content: json.RawMessage(`[]`)}
	for _, block := range []AnthropicContentBlock{call, result} {
		t.Run(block.Type, func(t *testing.T) {
			input, err := json.Marshal([]any{
				ResponsesInputItem{Role: "user", Content: json.RawMessage(`"Previous question"`)},
				serverToolReplayItem(block),
				ResponsesInputItem{Role: "assistant", Content: json.RawMessage(`"Existing answer"`)},
				ResponsesInputItem{Role: "user", Content: json.RawMessage(`"Continue"`)},
			})
			require.NoError(t, err)
			request, err := ResponsesToAnthropicRequest(&ResponsesRequest{Model: "claude-opus-5-5", Input: input})
			require.NoError(t, err)
			for _, message := range request.Messages {
				for _, got := range parseContentBlocks(message.Content) {
					require.NotEqual(t, block.Type, got.Type, "orphaned native search history must not reach Anthropic")
				}
			}
		})
	}
}
