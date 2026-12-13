package apicompat

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAnthropicNativeSearchRoundTrip(t *testing.T) {
	blocks := []AnthropicContentBlock{
		{Type: "text", Text: "Before search"},
		{Type: "server_tool_use", ID: "srvtoolu_one", Name: "web_search", Input: json.RawMessage(`{"query":"fixture one"}`)},
		{Type: "web_search_tool_result", ToolUseID: "srvtoolu_one", Content: json.RawMessage(`[{"type":"web_search_result","title":"Fixture","url":"https://example.com","encrypted_content":"fixture"}]`)},
		{Type: "text", Text: "Between searches"},
		{Type: "server_tool_use", ID: "srvtoolu_two", Name: "web_search", Input: json.RawMessage(`{"query":"fixture two"}`)},
		{Type: "web_search_tool_result", ToolUseID: "srvtoolu_two", Content: json.RawMessage(`[]`)},
		{Type: "tool_use", ID: "toolu_local", Name: "fixture", Input: json.RawMessage(`{"marker":"local"}`)},
	}
	for _, streamed := range []bool{true, false} {
		t.Run(map[bool]string{true: "stream", false: "buffered"}[streamed], func(t *testing.T) {
			var result *ResponsesResponse
			if !streamed {
				result = AnthropicToResponsesResponse(&AnthropicResponse{ID: "msg_native", Model: "claude-opus-5-5", Content: blocks,
					StopReason: AnthropicStopReasonPtr("tool_use")})
			} else {
				state := NewAnthropicEventToResponsesState()
				events := AnthropicEventToResponsesEvents(&AnthropicStreamEvent{Type: "message_start", Message: &AnthropicResponse{ID: "msg_native", Model: "claude-opus-5-5"}}, state)
				for idx, block := range blocks {
					start := block
					if block.Type == "text" {
						start.Text = ""
					}
					if block.Type == "server_tool_use" {
						start.Input = json.RawMessage(`{}`)
					}
					events = append(events, AnthropicEventToResponsesEvents(&AnthropicStreamEvent{Type: "content_block_start", Index: &idx, ContentBlock: &start}, state)...)
					if block.Type == "text" {
						events = append(events, AnthropicEventToResponsesEvents(&AnthropicStreamEvent{Type: "content_block_delta", Index: &idx, Delta: &AnthropicDelta{Type: "text_delta", Text: block.Text}}, state)...)
					}
					if block.Type == "server_tool_use" {
						for _, fragment := range []string{string(block.Input[:8]), string(block.Input[8:])} {
							events = append(events, AnthropicEventToResponsesEvents(&AnthropicStreamEvent{Type: "content_block_delta", Index: &idx, Delta: &AnthropicDelta{Type: "input_json_delta", PartialJSON: fragment}}, state)...)
						}
					}
					events = append(events, AnthropicEventToResponsesEvents(&AnthropicStreamEvent{Type: "content_block_stop", Index: &idx}, state)...)
				}
				AnthropicEventToResponsesEvents(&AnthropicStreamEvent{Type: "message_delta", Delta: &AnthropicDelta{StopReason: "tool_use"}, Usage: &AnthropicUsage{OutputTokens: 55}}, state)
				events = append(events, AnthropicEventToResponsesEvents(&AnthropicStreamEvent{Type: "message_stop"}, state)...)
				result = events[len(events)-1].Response
				added, done := map[int]string{}, map[int]string{}
				for _, event := range events {
					if event.Type == "response.output_item.added" {
						require.NotContains(t, added, event.OutputIndex)
						added[event.OutputIndex] = event.Item.ID
					}
					if event.Type == "response.output_item.done" {
						require.NotContains(t, done, event.OutputIndex)
						done[event.OutputIndex] = event.Item.ID
					}
				}
				require.Equal(t, added, done)
				for idx, output := range result.Output {
					require.Equal(t, added[idx], output.ID)
				}
			}
			require.Equal(t, "completed", result.Status)
			searches := 0
			for _, output := range result.Output {
				if output.Type == "web_search_call" {
					searches++
					require.Equal(t, "completed", output.Status)
					require.NotEmpty(t, output.Action.Query)
				}
			}
			require.Equal(t, 2, searches)
			items := make([]any, 0, len(result.Output)+1)
			for _, output := range result.Output {
				items = append(items, output)
			}
			items = append(items, ResponsesInputItem{Type: "function_call_output", CallID: toResponsesCallID("toolu_local"), Output: "local result"})
			input, err := json.Marshal(items)
			require.NoError(t, err)
			request, err := ResponsesToAnthropicRequest(&ResponsesRequest{Model: "claude-opus-5-5", Input: input})
			require.NoError(t, err)
			var replay []AnthropicContentBlock
			for _, message := range request.Messages {
				if message.Role != "assistant" {
					continue
				}
				var content []AnthropicContentBlock
				require.NoError(t, json.Unmarshal(message.Content, &content))
				replay = append(replay, content...)
			}
			require.Equal(t, blocks, replay, "each native call/result and local tool must replay once in original order")
		})
	}
}

func TestAnthropicNativeSearchPendingAndInvalidReplay(t *testing.T) {
	call := AnthropicContentBlock{Type: "server_tool_use", ID: "srvtoolu_pending", Name: "web_search", Input: json.RawMessage(`{"query":"fixture"}`)}
	response := AnthropicToResponsesResponse(&AnthropicResponse{Model: "claude-opus-5-5", Content: []AnthropicContentBlock{call}, StopReason: AnthropicStopReasonPtr("pause_turn")})
	require.Equal(t, "incomplete", response.Status)
	require.Equal(t, "in_progress", response.Output[0].Status)
	decoded, err := decodeServerToolReplay(response.Output[1].EncryptedContent)
	require.NoError(t, err)
	require.Equal(t, []AnthropicContentBlock{call}, decoded)
	for _, block := range []AnthropicContentBlock{{Type: "text", Text: "not a native tool"}, {Type: "server_tool_use", ID: "x", Name: "shell", Input: json.RawMessage(`{}`)}} {
		_, err := decodeServerToolReplay(serverToolReplayItem(block).EncryptedContent)
		require.Error(t, err)
	}
}

func TestAnthropicResponsesFailureDoesNotFinalizePartialTool(t *testing.T) {
	state := NewAnthropicEventToResponsesState()
	state.CreatedSent = true
	state.CurrentItemType = "function_call"
	state.CurrentArgs = `{"incomplete":`
	events := FinalizeAnthropicResponsesStream(state)
	require.Len(t, events, 1)
	require.Equal(t, "response.failed", events[0].Type)
	require.Empty(t, events[0].Response.Output)
	require.Nil(t, events[0].Response.Usage)
}
