package antigravity

import (
	"strings"

	"github.com/tidwall/gjson"
)

// GeminiOutput summarizes one response, not one chunk. It retains no payloads,
// signatures or media. The zero value also represents EOF before the first frame.
type GeminiOutput struct {
	Visible, Thought, Signature bool
	Refusal, Error              bool
	Abnormal                    string
	HasUsage                    bool
	Usage                       GeminiUsageMetadata
	otherResult                 bool
}

// Empty is an output decision, not a billing decision. A malformed finish
// without a visible answer is an error even after thinking has started.
func (o *GeminiOutput) Empty() bool {
	if o.Visible || o.Refusal || o.Error || o.otherResult {
		return false
	}
	return o.Abnormal != "" || (!o.Thought && !o.HasOutputTokens())
}

func (o *GeminiOutput) HasOutputTokens() bool {
	return o.Usage.CandidatesTokenCount > 0 || o.Usage.ThoughtsTokenCount > 0 || o.Usage.ImageOutputTokens() > 0
}

func (o *GeminiOutput) ClaudeUsage() ClaudeUsage {
	u := &o.Usage
	return ClaudeUsage{
		InputTokens:          max(u.PromptTokenCount-u.CachedContentTokenCount, 0),
		CacheReadInputTokens: u.CachedContentTokenCount,
		OutputTokens:         u.CandidatesTokenCount + u.ThoughtsTokenCount,
		ImageOutputTokens:    u.ImageOutputTokens(),
	}
}

func field(v gjson.Result, camel, snake string) gjson.Result {
	if f := v.Get(camel); f.Exists() {
		return f
	}
	return v.Get(snake)
}

func nonblank(v gjson.Result) bool {
	return v.Type == gjson.String && strings.TrimSpace(v.Str) != ""
}

func nonemptyArray(v gjson.Result) bool {
	return v.IsArray() && v.Get("0").Exists()
}

func hasToolOrMedia(part gjson.Result) bool {
	if fc := field(part, "functionCall", "function_call"); fc.IsObject() {
		if nonblank(fc.Get("name")) || nonblank(fc.Get("id")) || nonemptyArray(field(fc, "partialArgs", "partial_args")) {
			return true
		}
		if args := fc.Get("args"); args.IsObject() && strings.TrimSpace(args.Raw[1:len(args.Raw)-1]) != "" {
			return true
		}
	}
	if nonblank(field(part, "inlineData", "inline_data").Get("data")) ||
		nonblank(field(field(part, "fileData", "file_data"), "fileUri", "file_uri")) ||
		nonblank(field(part, "executableCode", "executable_code").Get("code")) ||
		nonblank(field(part, "audioTranscription", "audio_transcription").Get("text")) {
		return true
	}
	result := field(part, "codeExecutionResult", "code_execution_result")
	return nonblank(result.Get("outcome")) || nonblank(result.Get("output"))
}

// Observe accepts a complete JSON object, a JSON array, or one SSE data line.
func (o *GeminiOutput) Observe(data string) {
	data = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(data), "data:"))
	if !gjson.Valid(data) {
		return
	}
	v := gjson.Parse(data)
	if v.IsArray() {
		v.ForEach(func(_, item gjson.Result) bool {
			o.observeFrame(item)
			return true
		})
	} else {
		o.observeFrame(v)
	}
}

func (o *GeminiOutput) observeFrame(v gjson.Result) {
	if !v.IsObject() {
		o.otherResult = true
		return
	}
	o.observeMetadata(v)
	if inner := v.Get("response"); inner.IsObject() {
		v = inner
		o.observeMetadata(v)
	}
	candidates := v.Get("candidates")
	if field(v, "promptFeedback", "prompt_feedback").IsObject() && !nonemptyArray(candidates) {
		// A prompt feedback response is a request-level outcome, even when
		// the provider only supplies safety ratings.
		o.otherResult = true
	}
	if !candidates.IsArray() {
		return
	}
	candidates.ForEach(func(_, candidate gjson.Result) bool {
		fr := strings.ToUpper(strings.TrimSpace(field(candidate, "finishReason", "finish_reason").String()))
		switch {
		case refusalFinishReasons[fr]:
			o.Refusal = true
		case invalidOutputFinishReasons[fr] && o.Abnormal == "":
			o.Abnormal = strings.Clone(fr)
		case fr == "MAX_TOKENS":
			o.otherResult = true
		}
		grounding := field(candidate, "groundingMetadata", "grounding_metadata")
		if nonemptyArray(field(grounding, "groundingChunks", "grounding_chunks")) ||
			nonemptyArray(field(grounding, "webSearchQueries", "web_search_queries")) {
			o.Visible = true
		}
		candidate.Get("content.parts").ForEach(func(_, part gjson.Result) bool {
			if nonblank(field(part, "thoughtSignature", "thought_signature")) {
				o.Signature = true
			}
			if nonblank(part.Get("text")) || hasToolOrMedia(part) {
				if part.Get("thought").Bool() {
					o.Thought = true
				} else {
					o.Visible = true
				}
			}
			return true
		})
		return true
	})
}

func (o *GeminiOutput) observeMetadata(v gjson.Result) {
	if v.Get("error").IsObject() || v.Get("type").Str == "error" {
		o.Error = true
	}
	if field(v, "totalTokens", "total_tokens").Exists() {
		o.otherResult = true
	}
	feedback := field(v, "promptFeedback", "prompt_feedback")
	if block := field(feedback, "blockReason", "block_reason"); nonblank(block) && block.Str != "BLOCKED_REASON_UNSPECIFIED" {
		o.Refusal = true
	}
	u := field(v, "usageMetadata", "usage_metadata")
	if !u.IsObject() {
		return
	}
	// Gemini counters are cumulative, but a trailing frame may include only
	// some counters. An explicit zero replaces the prior value; absence does not.
	update := func(dst *int, camel, snake string) {
		if n := field(u, camel, snake); n.Type == gjson.Number || n.Type == gjson.String {
			*dst = int(n.Int())
			o.HasUsage = true
		}
	}
	update(&o.Usage.PromptTokenCount, "promptTokenCount", "prompt_token_count")
	update(&o.Usage.CachedContentTokenCount, "cachedContentTokenCount", "cached_content_token_count")
	update(&o.Usage.CandidatesTokenCount, "candidatesTokenCount", "candidates_token_count")
	update(&o.Usage.ThoughtsTokenCount, "thoughtsTokenCount", "thoughts_token_count")
	update(&o.Usage.TotalTokenCount, "totalTokenCount", "total_token_count")
	field(u, "candidatesTokensDetails", "candidates_tokens_details").ForEach(func(_, detail gjson.Result) bool {
		if detail.Get("modality").String() == "IMAGE" {
			if n := field(detail, "tokenCount", "token_count"); n.Exists() {
				o.Usage.CandidatesTokensDetails = []GeminiTokenDetail{{Modality: "IMAGE", TokenCount: int(n.Int())}}
				o.HasUsage = true
			}
			return false
		}
		return true
	})
}
