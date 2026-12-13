package apicompat

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

const (
	anthropicServerToolEnvelopePrefix     = "anthropic-server-tool-v1:"
	anthropicServerToolPairEnvelopePrefix = "anthropic-server-tool-v2:"
)

func serverToolReplayItem(blocks ...AnthropicContentBlock) ResponsesOutput {
	prefix := anthropicServerToolEnvelopePrefix
	if len(blocks) == 2 {
		prefix = anthropicServerToolPairEnvelopePrefix
	}
	raw, _ := json.Marshal(blocks)
	return ResponsesOutput{Type: "reasoning", ID: generateItemID(),
		EncryptedContent: prefix + base64.RawStdEncoding.EncodeToString(raw)}
}

func decodeServerToolReplay(envelope string) ([]AnthropicContentBlock, error) {
	prefix := anthropicServerToolEnvelopePrefix
	paired := strings.HasPrefix(envelope, anthropicServerToolPairEnvelopePrefix)
	if paired {
		prefix = anthropicServerToolPairEnvelopePrefix
	}
	if !strings.HasPrefix(envelope, prefix) {
		return nil, fmt.Errorf("invalid native tool history encoding")
	}
	raw, err := base64.RawStdEncoding.DecodeString(strings.TrimPrefix(envelope, prefix))
	if err != nil {
		return nil, fmt.Errorf("invalid native tool history encoding")
	}
	var blocks []AnthropicContentBlock
	if json.Unmarshal(raw, &blocks) != nil || (!paired && len(blocks) != 1) || (paired && len(blocks) != 2) {
		return nil, fmt.Errorf("invalid native search history")
	}
	for _, b := range blocks {
		if !(b.Type == "server_tool_use" && b.Name == "web_search" && b.ID != "" && json.Valid(b.Input)) &&
			!(b.Type == "web_search_tool_result" && b.ToolUseID != "" && json.Valid(b.Content)) {
			return nil, fmt.Errorf("invalid native search history block")
		}
	}
	if paired && (blocks[0].Type != "server_tool_use" || blocks[1].Type != "web_search_tool_result" || blocks[0].ID != blocks[1].ToolUseID) {
		return nil, fmt.Errorf("invalid native search history pair")
	}
	return blocks, nil
}

// Legacy clients may retain only one half of a v1 replay, or insert a user
// message between its halves. Keep complete pairs together in the assistant
// turn that announced the call; never invent missing search results.
func normalizeAnthropicNativeSearchPairing(messages []AnthropicMessage) []AnthropicMessage {
	type location struct{ message, block int }
	blocks := make([][]AnthropicContentBlock, len(messages))
	calls, results := map[string][]location{}, map[string][]location{}
	for i, message := range messages {
		if message.Role != "assistant" {
			continue
		}
		blocks[i] = parseContentBlocks(message.Content)
		for j, block := range blocks[i] {
			switch {
			case block.Type == "server_tool_use" && block.Name == "web_search":
				calls[block.ID] = append(calls[block.ID], location{i, j})
			case block.Type == "web_search_tool_result":
				results[block.ToolUseID] = append(results[block.ToolUseID], location{i, j})
			}
		}
	}
	if len(calls) == 0 && len(results) == 0 {
		return messages
	}
	remove := map[location]bool{}
	insert := map[location]AnthropicContentBlock{}
	for id, locations := range calls {
		matches := results[id]
		if id != "" && len(locations) == 1 && len(matches) == 1 {
			call, result := locations[0], matches[0]
			if call.message != result.message || result.block < call.block {
				insert[call] = blocks[result.message][result.block]
				remove[result] = true
			}
			continue
		}
		for _, call := range locations {
			// A trailing assistant call can be an intentional pause_turn resume.
			// Once a user/tool-result turn follows, it is incomplete old history.
			if id != "" && len(locations) == 1 && len(matches) == 0 && call.message == len(messages)-1 && call.block == len(blocks[call.message])-1 {
				continue
			}
			remove[call] = true
		}
	}
	for id, locations := range results {
		if id != "" && len(calls[id]) == 1 && len(locations) == 1 {
			continue
		}
		for _, result := range locations {
			remove[result] = true
		}
	}
	if len(remove) == 0 && len(insert) == 0 {
		return messages
	}
	out := make([]AnthropicMessage, 0, len(messages))
	for i, message := range messages {
		changed := false
		var content []AnthropicContentBlock
		for j, block := range blocks[i] {
			at := location{i, j}
			if remove[at] {
				changed = true
				continue
			}
			content = append(content, block)
			if result, ok := insert[at]; ok {
				content = append(content, result)
				changed = true
			}
		}
		if !changed {
			out = append(out, message)
		} else if len(content) > 0 {
			out = append(out, anthropicMessageFromBlocks(message.Role, content))
		}
	}
	return out
}

func nativeSearchAction(input json.RawMessage) *WebSearchAction {
	var args struct {
		Query string `json:"query"`
	}
	_ = json.Unmarshal(input, &args)
	return &WebSearchAction{Type: "search", Query: args.Query}
}

// Only an explicit pause_turn may publish an unfinished call for continuation.
// A dropped connection must never commit that half of the replay on its own.
func pendingNativeSearchReplayEvents(state *AnthropicEventToResponsesState) []ResponsesStreamEvent {
	if state.StopReason != "pause_turn" {
		return nil
	}
	indices := make([]int, 0, len(state.NativeSearchCalls))
	calls := make(map[int]AnthropicContentBlock, len(state.NativeSearchCalls))
	for id, call := range state.NativeSearchCalls {
		if id == state.NativeSearchID {
			continue
		}
		index := state.NativeSearchOutputs[id]
		indices = append(indices, index)
		calls[index] = call
	}
	sort.Ints(indices)
	var events []ResponsesStreamEvent
	for _, index := range indices {
		call := calls[index]
		replay := serverToolReplayItem(call)
		idx := state.OutputIndex
		state.OutputIndex++
		state.Outputs = append(state.Outputs, replay)
		events = append(events, makeResponsesEvent(state, "response.output_item.added", &ResponsesStreamEvent{OutputIndex: idx, Item: &replay}),
			makeResponsesEvent(state, "response.output_item.done", &ResponsesStreamEvent{OutputIndex: idx, Item: &replay}))
		delete(state.NativeSearchCalls, call.ID)
		delete(state.NativeSearchOutputs, call.ID)
	}
	return events
}

// Native tools execute upstream, not on the client. Keep their result paired with
// the call in an opaque replay item instead of dropping it or emitting a function call.
func handleAnthropicNativeSearch(evt *AnthropicStreamEvent, state *AnthropicEventToResponsesState) ([]ResponsesStreamEvent, bool) {
	if evt.Type == "content_block_start" && evt.ContentBlock != nil {
		block := *evt.ContentBlock
		if block.Type == "server_tool_use" && block.Name == "web_search" {
			events := closeCurrentResponsesItem(state)
			if state.NativeSearchCalls == nil {
				state.NativeSearchCalls = make(map[string]AnthropicContentBlock)
				state.NativeSearchOutputs = make(map[string]int)
			}
			state.NativeSearchCalls[block.ID] = block
			state.NativeSearchID = block.ID
			state.NativeSearchIndex = -1
			if evt.Index != nil {
				state.NativeSearchIndex = *evt.Index
			}
			state.NativeSearchArgs = ""
			item := ResponsesOutput{Type: "web_search_call", ID: generateItemID(), Status: "in_progress", Action: nativeSearchAction(block.Input)}
			idx := state.OutputIndex
			state.OutputIndex++
			state.NativeSearchOutputs[block.ID] = idx
			state.Outputs = append(state.Outputs, item)
			events = append(events, makeResponsesEvent(state, "response.output_item.added", &ResponsesStreamEvent{OutputIndex: idx, Item: &item}),
				makeResponsesEvent(state, "response.web_search_call.in_progress", &ResponsesStreamEvent{OutputIndex: idx, ItemID: item.ID}))
			return events, true
		}
		if block.Type == "web_search_tool_result" {
			call, ok := state.NativeSearchCalls[block.ToolUseID]
			if !ok {
				return nil, true
			}
			events := closeCurrentResponsesItem(state)
			idx := state.NativeSearchOutputs[block.ToolUseID]
			item := state.Outputs[idx]
			item.Status = "completed"
			state.Outputs[idx] = item
			events = append(events,
				makeResponsesEvent(state, "response.web_search_call.completed", &ResponsesStreamEvent{OutputIndex: idx, ItemID: item.ID}),
				makeResponsesEvent(state, "response.output_item.done", &ResponsesStreamEvent{OutputIndex: idx, Item: &item}),
			)
			replay := serverToolReplayItem(call, block)
			idx = state.OutputIndex
			state.OutputIndex++
			state.Outputs = append(state.Outputs, replay)
			events = append(events, makeResponsesEvent(state, "response.output_item.added", &ResponsesStreamEvent{OutputIndex: idx, Item: &replay}),
				makeResponsesEvent(state, "response.output_item.done", &ResponsesStreamEvent{OutputIndex: idx, Item: &replay}))
			delete(state.NativeSearchCalls, block.ToolUseID)
			delete(state.NativeSearchOutputs, block.ToolUseID)
			return events, true
		}
	}
	if state.NativeSearchID == "" || evt.Index == nil || *evt.Index != state.NativeSearchIndex {
		return nil, false
	}
	if evt.Type == "content_block_delta" && evt.Delta != nil {
		state.NativeSearchArgs += evt.Delta.PartialJSON
		return nil, true
	}
	if evt.Type == "content_block_stop" {
		id := state.NativeSearchID
		call := state.NativeSearchCalls[id]
		if state.NativeSearchArgs != "" {
			call.Input = json.RawMessage(state.NativeSearchArgs)
		}
		state.NativeSearchCalls[id] = call
		idx := state.NativeSearchOutputs[id]
		state.Outputs[idx].Action = nativeSearchAction(call.Input)
		state.NativeSearchID, state.NativeSearchArgs = "", ""
		return []ResponsesStreamEvent{makeResponsesEvent(state, "response.web_search_call.searching", &ResponsesStreamEvent{
			OutputIndex: idx, ItemID: state.Outputs[idx].ID})}, true
	}
	return nil, false
}

// Failure is distinct from a normal stop. Never finalize incomplete tool JSON as a call.
func FailAnthropicResponsesStream(state *AnthropicEventToResponsesState, code, message string) ResponsesStreamEvent {
	if state.ResponseID == "" {
		state.ResponseID = generateResponsesID()
	}
	state.CompletedSent = true
	event := makeResponsesCompletedEvent(state, "failed", nil)
	event.Type = "response.failed"
	event.Response.Usage = nil
	event.Response.Error = &ResponsesError{Code: code, Message: message}
	return event
}
