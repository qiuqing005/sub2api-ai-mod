package apicompat

import "errors"

// These are per conversion, independent of the transport's per-line limits.
// Count retained payload bytes, not SSE framing or Go allocation overhead.
const (
	maxChatStreamBytes  = 8 << 20
	maxChatStreamBlocks = 4096
	maxChatStreamTools  = 256
)

var (
	errChatStreamBytes  = errors.New("chat stream buffer byte limit exceeded")
	errChatStreamBlocks = errors.New("chat stream block limit exceeded")
	errChatStreamTools  = errors.New("chat stream tool limit exceeded")
	errChatToolIdentity = errors.New("ambiguous or conflicting chat tool call identity")
	errChatToolJSON     = errors.New("invalid tool call arguments from upstream: invalid JSON")
)

// ChatStreamGuard tracks one stream. Only tool metadata is kept here; each
// converter owns its argument buffers. The zero value is ready for use.
type ChatStreamGuard struct {
	bytes, blocks int
	choice        int
	tools         map[int]*ChatToolCall
	byID          map[string]int
}

func (g *ChatStreamGuard) reserve(size int, newBlock bool) error {
	if size > maxChatStreamBytes-g.bytes {
		return errChatStreamBytes
	}
	if newBlock {
		if g.blocks >= maxChatStreamBlocks {
			return errChatStreamBlocks
		}
		g.blocks++
	}
	g.bytes += size
	return nil
}

func (g *ChatStreamGuard) upstreamSlot(choice ChatChunkChoice, call ChatToolCall) (int, error) {
	if choice.Index != g.choice || (call.Index != nil && *call.Index < 0) {
		return 0, errChatToolIdentity
	}
	slot := chatToolCallSlot(&ChatCompletionsToResponsesStreamState{ToolCalls: g.tools}, call)
	if known, ok := g.byID[call.ID]; ok {
		if call.Index != nil && slot != known {
			return 0, errChatToolIdentity
		}
		return known, nil
	}
	if call.Index != nil {
		return slot, nil
	}
	if call.ID == "" {
		// "Continue last" is safe only with a single possible owner.
		if len(g.tools) > 1 || len(choice.Delta.ToolCalls) > 1 {
			return 0, errChatToolIdentity
		}
		for key := range g.tools {
			return key, nil // the sole upstream index can be sparse
		}
	} else if len(g.byID) != len(g.tools) {
		// A new ID could instead identify an earlier anonymous call.
		return 0, errChatToolIdentity
	}
	// The default next slot can be occupied by a sparse explicit index.
	for g.tools[slot] != nil {
		slot++
	}
	return slot, nil
}

// Keep the upstream index as a lookup key, but give the converters a dense
// first-seen index: the Responses finalizer walks [0, len(ToolCalls)).
func (g *ChatStreamGuard) toolSlot(choice ChatChunkChoice, call ChatToolCall, announced func(int) bool) (*int, error) {
	if g.tools == nil {
		g.choice = choice.Index
		g.tools = make(map[int]*ChatToolCall)
		g.byID = make(map[string]int)
	}
	slot, err := g.upstreamSlot(choice, call)
	if err != nil {
		return nil, err
	}
	stored := g.tools[slot]
	if stored == nil {
		if len(g.tools) >= maxChatStreamTools {
			return nil, errChatStreamTools
		}
		if err := g.reserve(len(call.ID)+len(call.Function.Name), true); err != nil {
			return nil, err
		}
		index := len(g.tools)
		stored = &ChatToolCall{Index: &index, ID: call.ID, Function: ChatFunctionCall{Name: call.Function.Name}}
		g.tools[slot] = stored
		if call.ID != "" {
			g.byID[call.ID] = slot
		}
	} else {
		if call.ID != "" && stored.ID != call.ID {
			// Only an explicit index can bind a late ID. Never replace an
			// ID (including a generated one) already sent to the client.
			if stored.ID != "" || call.Index == nil || announced(*stored.Index) {
				return nil, errChatToolIdentity
			}
			if err := g.reserve(len(call.ID), false); err != nil {
				return nil, err
			}
			stored.ID = call.ID
			g.byID[call.ID] = slot
		}
		if name := call.Function.Name; name != "" && name != stored.Function.Name {
			if stored.Function.Name != "" {
				return nil, errChatToolIdentity
			}
			if err := g.reserve(len(name), false); err != nil {
				return nil, err
			}
			stored.Function.Name = name
		}
	}
	if err := g.reserve(len(call.Function.Arguments), false); err != nil {
		return nil, err
	}
	return stored.Index, nil
}

// PrepareResponsesChunk normalizes the scanner-owned chunk in place before
// the Responses bridge accumulates text, reasoning, refusals and arguments.
func (g *ChatStreamGuard) PrepareResponsesChunk(chunk *ChatCompletionsChunk, state *ChatCompletionsToResponsesStreamState) error {
	announced := func(i int) bool {
		// Do not rebind an earlier entry in the same not-yet-converted chunk.
		return state.ToolCalls[i] == nil || state.toolAnnounced[i]
	}
	for _, choice := range chunk.Choices {
		d := choice.Delta
		for _, text := range []*string{d.reasoningText(), d.Content, d.Refusal} {
			if text != nil {
				if err := g.reserve(len(*text), false); err != nil {
					return err
				}
			}
		}
		for i, call := range d.ToolCalls {
			index, err := g.toolSlot(choice, call, announced)
			if err != nil {
				return err
			}
			d.ToolCalls[i].Index = index
		}
	}
	return nil
}
