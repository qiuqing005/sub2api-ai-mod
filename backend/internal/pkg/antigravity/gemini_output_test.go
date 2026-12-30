package antigravity

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestGeminiOutputClassification(t *testing.T) {
	for name, part := range map[string]string{
		"blank": `{"text":"  \n"}`, "signature": `{"thought_signature":"only"}`,
		"thought shell": `{"thought":true,"thoughtSignature":"only"}`, "tool shell": `{"functionCall":{"args":{}}}`,
		"empty media": `{"inlineData":{"mimeType":"image/png"},"file_data":{},"codeExecutionResult":{}}`,
	} {
		t.Run(name, func(t *testing.T) {
			var o GeminiOutput
			o.Observe(`data: {"response":{"candidates":[{"content":{"parts":[` + part + `]},"finishReason":"STOP"}]}}`)
			require.True(t, o.Empty())
			require.False(t, o.Visible || o.Thought)
		})
	}
	for name, part := range map[string]string{
		"text": `{"text":"answer","thoughtSignature":"s"}`,
		"call": `{"functionCall":{"name":"read","args":{}}}`,
		"id":   `{"function_call":{"id":"fn"}}`, "args": `{"functionCall":{"args":{"x":1}}}`,
		"partial": `{"function_call":{"partial_args":[{"jsonPath":"$.x"}]}}`,
		"inline":  `{"inline_data":{"data":"aQ=="}}`, "file": `{"fileData":{"fileUri":"gs://bucket/a"}}`,
		"audio": `{"audio_transcription":{"text":"transcript"}}`, "code": `{"executableCode":{"code":"print(1)"}}`,
		"result": `{"code_execution_result":{"outcome":"OUTCOME_OK"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			var o GeminiOutput
			o.Observe(`{"candidates":[{},{"content":{"parts":[` + part + `]}}]}`)
			o.Observe(`{"response":{"candidates":[{"finish_reason":"MALFORMED_RESPONSE"}]}}`)
			require.True(t, o.Visible)
			require.False(t, o.Empty())
		})
	}
	var o GeminiOutput
	o.Observe(`{"candidates":[{"content":{"parts":[{"thought":true,"text":"plan","thoughtSignature":"s"}]}}]}`)
	require.True(t, o.Thought && o.Signature && !o.Visible)
	require.False(t, o.Empty())
	o.Observe(`{"candidates":[{"finishReason":"UNEXPECTED_TOOL_CALL"}]}`)
	require.True(t, o.Empty())
	require.Equal(t, "UNEXPECTED_TOOL_CALL", o.Abnormal)
	for _, frame := range []string{
		`{"response":{"prompt_feedback":{"block_reason":"SAFETY"}}}`,
		`{"candidates":[{"finishReason":"IMAGE_PROHIBITED_CONTENT"}]}`,
		`{"error":{"status":"INTERNAL"}}`, `{"usageMetadata":{"thoughtsTokenCount":3}}`,
		`{"candidates":[{"grounding_metadata":{"grounding_chunks":[{"web":{"uri":"x"}}]}}]}`,
		`[{"candidates":[]},{"candidates":[{"content":{"parts":[{"text":"hello"}]}}]}]`,
	} {
		var response GeminiOutput
		response.Observe(frame)
		require.False(t, response.Empty(), frame)
	}
}

func TestGeminiOutputOverridePreservesEmptyAndDeferredFinish(t *testing.T) {
	p := NewStreamingProcessor("gemini")
	p.OverrideUsage(ClaudeUsage{InputTokens: 12})
	require.Empty(t, p.ProcessLine(`data: {"usageMetadata":{"promptTokenCount":12}}`))
	require.False(t, p.MessageStartSent())
	require.Contains(t, string(p.ProcessLine(`data: {"candidates":[{"content":{"parts":[{"text":"ok"}]},"finishReason":"STOP"}]}`)), `"input_tokens":12`)

	corrected := ClaudeUsage{InputTokens: 8, CacheReadInputTokens: 4, OutputTokens: 9, ImageOutputTokens: 2}
	p.OverrideUsage(corrected)
	final, usage := p.Finish()
	require.Equal(t, &corrected, usage)
	require.Contains(t, string(final), `"cache_read_input_tokens":4`)
	require.Contains(t, string(final), `"output_tokens":9`)
	require.Contains(t, string(final), `"image_output_tokens":2`)
	require.Contains(t, string(final), "event: message_stop")
	p.OverrideUsage(ClaudeUsage{OutputTokens: 11})
	late, latest := p.Finish()
	require.Empty(t, late)
	require.Equal(t, 11, latest.OutputTokens)
}

func TestGeminiOutputUsageAcrossFrames(t *testing.T) {
	p := NewStreamingProcessor("gemini")
	require.Empty(t, p.ProcessLine(`data: {"usageMetadata":{"promptTokenCount":15,"cachedContentTokenCount":4},"response":{"candidates":[{"content":{"parts":[{"thoughtSignature":"s"}]}}]}}`))
	require.False(t, p.MessageStartSent())
	text := p.ProcessLine(`data: {"response":{"candidates":[{"content":{"parts":[{"text":"answer"}]}}],"usageMetadata":{"thoughtsTokenCount":3,"candidatesTokenCount":5}}}`)
	require.Contains(t, string(text), `"input_tokens":11`)
	require.Empty(t, p.ProcessLine(`data: {"candidates":[{"finishReason":"MAX_TOKENS"}]}`))
	p.ProcessLine(`data: {"usage_metadata":{"candidates_token_count":7,"candidates_tokens_details":[{"modality":"IMAGE","token_count":2}]}}`)
	p.ProcessLine(`data: {"usageMetadata":{"thoughtsTokenCount":0}}`)
	p.ProcessLine(`data: {"usageMetadata":{}}`)
	final, usage := p.Finish()
	require.Contains(t, string(final), `"output_tokens":7`)
	require.Contains(t, string(final), `"stop_reason":"max_tokens"`)
	require.Equal(t, &ClaudeUsage{InputTokens: 11, CacheReadInputTokens: 4, OutputTokens: 7, ImageOutputTokens: 2}, usage)
}
