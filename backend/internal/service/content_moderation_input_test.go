package service

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestExtractContentModerationInput_AutoDetectGatewayProtocolsPreservesRawText(t *testing.T) {
	tests := []struct {
		name string
		body string
		want string
	}{
		{
			name: "responses",
			body: `{"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"first line\n\n  latest response"}]}]}`,
			want: "first line\n\n  latest response",
		},
		{
			name: "chat completions",
			body: `{"messages":[{"role":"assistant","content":"old"},{"role":"user","content":"latest chat\n  prompt"}]}`,
			want: "latest chat\n  prompt",
		},
		{
			name: "anthropic messages",
			body: `{"messages":[{"role":"user","content":[{"type":"text","text":"latest anthropic\n\nprompt"}]}]}`,
			want: "latest anthropic\n\nprompt",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			input := ExtractContentModerationInput("", []byte(tt.body))
			require.Equal(t, tt.want, input.RawText)
		})
	}
}

// 当数组末尾不是用户消息时（典型场景：Agent 工具循环结束于 tool/assistant），
// 应直接跳过审计——不再回溯查找历史中的某条用户消息。

func TestExtractContentModerationInput_AnthropicAgentToolLoopSkipsAudit(t *testing.T) {
	body := []byte(`{
		"messages": [
			{"role":"user","content":"调用一下天气工具"},
			{"role":"assistant","content":[{"type":"tool_use","id":"tool_1","name":"weather","input":{}}]},
			{"role":"user","content":[{"type":"tool_result","tool_use_id":"tool_1","content":"晴 25 度"}]}
		]
	}`)

	input := ExtractContentModerationInput(ContentModerationProtocolAnthropicMessages, body)

	require.Empty(t, input.Text)
	require.Empty(t, input.Images)
}

func TestExtractContentModerationInput_AnthropicFirstTurnExtractsUser(t *testing.T) {
	body := []byte(`{
		"messages": [
			{"role":"user","content":"Q1"}
		]
	}`)

	input := ExtractContentModerationInput(ContentModerationProtocolAnthropicMessages, body)

	require.Equal(t, "Q1", input.Text)
}

func TestExtractContentModerationInput_AnthropicMultiTurnExtractsLatestUser(t *testing.T) {
	body := []byte(`{
		"messages": [
			{"role":"user","content":"Q1"},
			{"role":"assistant","content":"A1"},
			{"role":"user","content":"Q2"}
		]
	}`)

	input := ExtractContentModerationInput(ContentModerationProtocolAnthropicMessages, body)

	require.Equal(t, "Q2", input.Text)
}

func TestExtractContentModerationInput_AnthropicTrailingSystemExtractsLatestUser(t *testing.T) {
	body := []byte(`{
		"messages": [
			{"role":"user","content":"Q1"},
			{"role":"assistant","content":"A1"},
			{"role":"user","content":"Q2"},
			{"role":"system","content":"request metadata"}
		]
	}`)

	input := ExtractContentModerationInput(ContentModerationProtocolAnthropicMessages, body)

	require.Equal(t, "Q2", input.Text)
}

func TestExtractContentModerationInput_AnthropicStreamResendExtractsResend(t *testing.T) {
	body := []byte(`{
		"messages": [
			{"role":"user","content":"原问题"},
			{"role":"assistant","content":"部分回答……"},
			{"role":"user","content":"重发"}
		]
	}`)

	input := ExtractContentModerationInput(ContentModerationProtocolAnthropicMessages, body)

	require.Equal(t, "重发", input.Text)
}

func TestExtractContentModerationInput_OpenAIChatAgentToolLoopSkipsAudit(t *testing.T) {
	body := []byte(`{
		"messages": [
			{"role":"system","content":"sys"},
			{"role":"user","content":"列出我的订单"},
			{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"orders","arguments":"{}"}}]},
			{"role":"tool","tool_call_id":"call_1","content":"[]"}
		]
	}`)

	input := ExtractContentModerationInput(ContentModerationProtocolOpenAIChat, body)

	require.Empty(t, input.Text)
	require.Empty(t, input.Images)
}

func TestExtractContentModerationInput_OpenAIChatMultiTurnExtractsLatestUser(t *testing.T) {
	body := []byte(`{
		"messages": [
			{"role":"user","content":"Q1"},
			{"role":"assistant","content":"A1"},
			{"role":"user","content":"Q2"}
		]
	}`)

	input := ExtractContentModerationInput(ContentModerationProtocolOpenAIChat, body)

	require.Equal(t, "Q2", input.Text)
}

func TestExtractContentModerationInput_GeminiAgentToolLoopSkipsAudit(t *testing.T) {
	body := []byte(`{
		"contents": [
			{"role":"user","parts":[{"text":"查询天气"}]},
			{"role":"model","parts":[{"functionCall":{"name":"weather","args":{}}}]},
			{"role":"user","parts":[{"functionResponse":{"name":"weather","response":{"temp":25}}}]}
		]
	}`)

	input := ExtractContentModerationInput(ContentModerationProtocolGemini, body)

	require.Empty(t, input.Text)
	require.Empty(t, input.Images)
}

func TestExtractContentModerationInput_GeminiFirstTurnExtractsUser(t *testing.T) {
	body := []byte(`{
		"contents": [
			{"role":"user","parts":[{"text":"你好"}]}
		]
	}`)

	input := ExtractContentModerationInput(ContentModerationProtocolGemini, body)

	require.Equal(t, "你好", input.Text)
}

func TestExtractContentModerationInput_GeminiMultiTurnExtractsLatestUser(t *testing.T) {
	body := []byte(`{
		"contents": [
			{"role":"user","parts":[{"text":"Q1"}]},
			{"role":"model","parts":[{"text":"A1"}]},
			{"role":"user","parts":[{"text":"Q2"}]}
		]
	}`)

	input := ExtractContentModerationInput(ContentModerationProtocolGemini, body)

	require.Equal(t, "Q2", input.Text)
}

func TestExtractContentModerationInput_ResponsesAgentToolLoopSkipsAudit(t *testing.T) {
	body := []byte(`{
		"input":[
			{"type":"message","role":"user","content":[{"type":"input_text","text":"运行测试"}]},
			{"type":"function_call","call_id":"call_1","name":"run_tests","arguments":"{}"},
			{"type":"function_call_output","call_id":"call_1","output":"all passed"}
		]
	}`)

	input := ExtractContentModerationInput(ContentModerationProtocolOpenAIResponses, body)

	require.Empty(t, input.Text)
	require.Empty(t, input.Images)
}

func TestExtractContentModerationInput_ResponsesLastUserMessageExtracted(t *testing.T) {
	body := []byte(`{
		"input":[
			{"type":"message","role":"user","content":[{"type":"input_text","text":"first"}]},
			{"type":"message","role":"assistant","content":[{"type":"output_text","text":"answer"}]},
			{"type":"message","role":"user","content":[{"type":"input_text","text":"latest"}]}
		]
	}`)

	input := ExtractContentModerationInput(ContentModerationProtocolOpenAIResponses, body)

	require.Equal(t, "latest", input.Text)
}

func TestExtractContentModerationInput_ResponsesLastIsAssistantSkipped(t *testing.T) {
	body := []byte(`{
		"input":[
			{"type":"message","role":"user","content":[{"type":"input_text","text":"q1"}]},
			{"type":"message","role":"assistant","content":[{"type":"output_text","text":"a1"}]}
		]
	}`)

	input := ExtractContentModerationInput(ContentModerationProtocolOpenAIResponses, body)

	require.Empty(t, input.Text)
	require.Empty(t, input.Images)
}

func TestExtractCyberPolicyAuditInput_PreservesToolContinuations(t *testing.T) {
	tests := []struct {
		name string
		body string
		want string
	}{
		{
			name: "chat completions tool result and assistant tail",
			body: `{"messages":[{"role":"user","content":"inspect artifact"},{"role":"assistant","tool_calls":[{"id":"call_1","type":"function","function":{"name":"inspect","arguments":"{}"}}]},{"role":"tool","tool_call_id":"call_1","content":"{\"status\":\"blocked\"}"},{"role":"assistant","content":"summarizing"}]}`,
			want: "inspect artifact\n{\"status\":\"blocked\"}",
		},
		{
			name: "responses function output and assistant tail",
			body: `{"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"run inspection"}]},{"type":"function_call","call_id":"call_1","name":"inspect","arguments":"{}"},{"type":"function_call_output","call_id":"call_1","output":"blocked output"},{"type":"message","role":"assistant","content":[{"type":"output_text","text":"summarizing"}]}]}`,
			want: "run inspection\nblocked output",
		},
		{
			name: "incremental responses output only",
			body: `{"previous_response_id":"resp_1","input":[{"type":"function_call_output","call_id":"call_1","output":"incremental blocked output"}]}`,
			want: "incremental blocked output",
		},
		{
			name: "incremental tool search output only",
			body: `{"previous_response_id":"resp_1","input":[{"type":"tool_search_output","call_id":"call_1","output":{"query":"audit","risk_phrase":"retain this evidence"}}]}`,
			want: `{"query":"audit","risk_phrase":"retain this evidence"}`,
		},
		{
			name: "new tool search tools output only",
			body: `{"previous_response_id":"resp_1","input":[{"type":"tool_search_output","call_id":"call_1","status":"completed","tools":[{"type":"function","name":"retain_evidence"}]}]}`,
			want: `[{"type":"function","name":"retain_evidence"}]`,
		},
		{
			name: "mixed tool search output and tools retains both",
			body: `{"previous_response_id":"resp_1","input":[{"type":"tool_search_output","call_id":"call_1","output":"","tools":[{"type":"function","name":"retain_evidence"}]}]}`,
			want: `[{"type":"function","name":"retain_evidence"}]`,
		},
		{
			name: "mixed nonempty tool search output and tools retains both",
			body: `{"previous_response_id":"resp_1","input":[{"type":"tool_search_output","call_id":"call_1","output":"legacy evidence","tools":[{"type":"function","name":"new_evidence"}]}]}`,
			want: "legacy evidence\n" + `[{"type":"function","name":"new_evidence"}]`,
		},
		{
			name: "chat messages take precedence over unrelated input",
			body: `{"input":"benign decoy","messages":[{"role":"user","content":"actual chat prompt"},{"role":"assistant","content":"partial answer"}]}`,
			want: "actual chat prompt",
		},
		{
			name: "structured function output retains sibling fields",
			body: `{"input":[{"type":"function_call_output","call_id":"call_1","output":{"text":"benign summary","command":"retain sibling evidence"}}]}`,
			want: `{"text":"benign summary","command":"retain sibling evidence"}`,
		},
		{
			name: "anthropic tool result and assistant tail",
			body: `{"messages":[{"role":"user","content":[{"type":"text","text":"review server"}]},{"role":"assistant","content":[{"type":"tool_use","id":"tool_1","name":"inspect","input":{}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"tool_1","content":"blocked command output"}]},{"role":"assistant","content":[{"type":"text","text":"summarizing"}]}]}`,
			want: "review server\nblocked command output",
		},
		{
			name: "incremental anthropic tool result only",
			body: `{"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"tool_1","content":[{"type":"text","text":"incremental anthropic output"}]}]}]}`,
			want: `[{"type":"text","text":"incremental anthropic output"}]`,
		},
		{
			name: "latest genuine user before assistant tail",
			body: `{"messages":[{"role":"user","content":"first"},{"role":"assistant","content":"answer"},{"role":"user","content":"  latest exact user text  "},{"role":"assistant","content":"partial answer"}]}`,
			want: "  latest exact user text  ",
		},
		{
			name: "injected system reminder does not replace genuine user",
			body: `{"messages":[{"role":"user","content":"genuine user prompt"},{"role":"assistant","content":"answer"},{"role":"user","content":"<system-reminder>internal state</system-reminder>"},{"role":"assistant","content":"tail"}]}`,
			want: "genuine user prompt\n<system-reminder>internal state</system-reminder>",
		},
		{
			name: "responses input text reminder is retained after genuine user",
			body: `{"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"genuine responses prompt"}]},{"type":"input_text","text":"<system-reminder>responses state</system-reminder>"}]}`,
			want: "genuine responses prompt\n<system-reminder>responses state</system-reminder>",
		},
		{
			name: "reminder-only user input remains reviewable",
			body: `{"messages":[{"role":"user","content":[{"type":"text","text":"<system-reminder>only state</system-reminder>"}]}]}`,
			want: "<system-reminder>only state</system-reminder>",
		},
		{
			name: "earlier message reminder remains before later genuine user",
			body: `{"messages":[{"role":"user","content":"<system-reminder>earlier trigger</system-reminder>"},{"role":"assistant","content":"answer"},{"role":"user","content":"later benign prompt"}]}`,
			want: "<system-reminder>earlier trigger</system-reminder>\nlater benign prompt",
		},
		{
			name: "earlier responses reminder remains before later genuine user",
			body: `{"input":[{"type":"input_text","text":"<system-reminder>earlier trigger</system-reminder>"},{"type":"message","role":"assistant","content":[{"type":"output_text","text":"answer"}]},{"type":"input_text","text":"later benign prompt"}]}`,
			want: "<system-reminder>earlier trigger</system-reminder>\nlater benign prompt",
		},
		{
			name: "embedded reminder after ordinary prefix remains reviewable",
			body: `{"messages":[{"role":"user","content":"ordinary prefix\n<system-reminder>embedded trigger</system-reminder>"},{"role":"assistant","content":"answer"},{"role":"user","content":"later benign prompt"}]}`,
			want: "ordinary prefix\n<system-reminder>embedded trigger</system-reminder>\nlater benign prompt",
		},
		{
			name: "embedded responses reminder after ordinary prefix remains reviewable",
			body: `{"input":[{"type":"input_text","text":"ordinary prefix\n<system-reminder>embedded responses trigger</system-reminder>"},{"type":"message","role":"assistant","content":[{"type":"output_text","text":"answer"}]},{"type":"input_text","text":"later benign prompt"}]}`,
			want: "ordinary prefix\n<system-reminder>embedded responses trigger</system-reminder>\nlater benign prompt",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ExtractCyberPolicyAuditInput("", []byte(tt.body))
			require.Equal(t, tt.want, got.Text)
			require.False(t, got.Truncated)
			require.Equal(t, len([]rune(tt.want)), got.OriginalLength)
		})
	}
}

func TestExtractCyberPolicyAuditInput_UsesExplicitProtocolShape(t *testing.T) {
	mixed := []byte(`{"input":"responses input","messages":[{"role":"user","content":"messages input"},{"role":"assistant","content":"tail"}]}`)
	tests := []struct {
		name     string
		protocol string
		body     []byte
		want     string
	}{
		{name: "chat uses messages", protocol: ContentModerationProtocolOpenAIChat, body: mixed, want: "messages input"},
		{name: "anthropic uses messages", protocol: ContentModerationProtocolAnthropicMessages, body: mixed, want: "messages input"},
		{name: "responses uses input", protocol: ContentModerationProtocolOpenAIResponses, body: mixed, want: "responses input"},
		{
			name:     "chat compatibility falls back to responses shape when messages missing",
			protocol: ContentModerationProtocolOpenAIChat,
			body:     []byte(`{"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"compat input"}]}]}`),
			want:     "compat input",
		},
		{
			name:     "responses compatibility falls back to messages when input missing",
			protocol: ContentModerationProtocolOpenAIResponses,
			body:     []byte(`{"messages":[{"role":"user","content":"legacy responses input"}]}`),
			want:     "legacy responses input",
		},
		{
			name:     "responses compatibility treats null input as missing",
			protocol: ContentModerationProtocolOpenAIResponses,
			body:     []byte(`{"input":null,"messages":[{"role":"user","content":"legacy responses input"}]}`),
			want:     "legacy responses input",
		},
		{
			name:     "responses compatibility uses legacy string prompt",
			protocol: ContentModerationProtocolOpenAIResponses,
			body:     []byte(`{"prompt":"legacy prompt input"}`),
			want:     "legacy prompt input",
		},
		{
			name:     "responses compatibility messages win over legacy string prompt",
			protocol: ContentModerationProtocolOpenAIResponses,
			body:     []byte(`{"input":null,"messages":[{"role":"user","content":"legacy responses input"}],"prompt":"decoy prompt"}`),
			want:     "legacy responses input",
		},
		{
			name:     "responses reusable prompt object remains reviewable",
			protocol: ContentModerationProtocolOpenAIResponses,
			body:     []byte(`{"prompt":{"id":"pmpt_123","variables":{"request":"review this"}}}`),
			want:     `{"id":"pmpt_123","variables":{"request":"review this"}}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ExtractCyberPolicyAuditInput(tt.protocol, tt.body)
			require.Equal(t, tt.want, got.Text)
		})
	}
}

func TestExtractCyberPolicyAuditInput_ResponsesMatchesIngressNormalization(t *testing.T) {
	requests := []string{
		`{"input":null,"messages":[{"role":"user","content":"legacy responses input"}]}`,
		`{"prompt":"legacy prompt input"}`,
		`{"input":"native input","messages":[{"role":"user","content":"decoy messages"}]}`,
		`{"input":null,"messages":[{"role":"user","content":"messages win"}],"prompt":"decoy prompt"}`,
	}

	for _, request := range requests {
		normalized, _, err := normalizeOpenAIResponsesLegacyIngress([]byte(request))
		require.NoError(t, err)
		want := ExtractCyberPolicyAuditInput(ContentModerationProtocolOpenAIResponses, normalized)
		got := ExtractCyberPolicyAuditInput(ContentModerationProtocolOpenAIResponses, []byte(request))
		require.Equal(t, want.Text, got.Text, "request=%s normalized=%s", request, normalized)
		require.Equal(t, want.Truncated, got.Truncated, "request=%s normalized=%s", request, normalized)
		require.Equal(t, want.OriginalLength, got.OriginalLength, "request=%s normalized=%s", request, normalized)
		require.Equal(t, want.ConversationJSON, got.ConversationJSON, "request=%s normalized=%s", request, normalized)
		require.Equal(t, request, got.FullText, "raw request must remain unchanged")
	}
}

func TestExtractCyberPolicyAuditInput_TruncatesWithHeadAndTailMetadata(t *testing.T) {
	prompt := strings.Repeat("头", 40_000) + strings.Repeat("中", 40_000) + strings.Repeat("尾", 40_000)
	body := []byte(`{"input":` + mustMarshalJSONString(t, prompt) + `}`)

	got := ExtractCyberPolicyAuditInput("", body)

	require.True(t, got.Truncated)
	require.Equal(t, 120_000, got.OriginalLength)
	require.LessOrEqual(t, len([]rune(got.Text)), maxContentModerationAuditInputRunes)
	require.True(t, strings.HasPrefix(got.Text, strings.Repeat("头", 128)))
	require.True(t, strings.HasSuffix(got.Text, strings.Repeat("尾", 128)))
}

func TestExtractCyberPolicyAuditInput_OversizedBodyStillExtractsSelectedPrompt(t *testing.T) {
	padding := strings.Repeat("x", 600_000)
	body := []byte(`{"metadata_before":` + mustMarshalJSONString(t, padding) +
		`,"input":"actual selected prompt","metadata_after":` + mustMarshalJSONString(t, padding) + `}`)

	got := ExtractCyberPolicyAuditInput(ContentModerationProtocolOpenAIResponses, body)

	require.False(t, got.Truncated)
	require.Equal(t, "actual selected prompt", got.Text)
	require.Equal(t, len([]rune(got.Text)), got.OriginalLength)
}

func TestExtractCyberPolicyAuditInput_OmitsBodiesAboveSafeExtractionLimit(t *testing.T) {
	prompt := strings.Repeat("x", maxContentModerationAuditBodyBytes)
	body := []byte(`{"input":` + mustMarshalJSONString(t, prompt) + `}`)

	got := ExtractCyberPolicyAuditInput(ContentModerationProtocolOpenAIResponses, body)

	require.Equal(t, contentModerationAuditBodyTooLargeMarker, got.Text)
	require.True(t, got.Truncated)
	require.Equal(t, len(body), got.OriginalLength)
	require.NotContains(t, got.Text, strings.Repeat("x", 128))
}

func TestExtractCyberPolicyAuditInput_OversizedPromptRetainsMiddleEvidence(t *testing.T) {
	const evidence = "CYBER-EVIDENCE-IN-PROMPT-MIDDLE"
	prompt := strings.Repeat("a", 700_000) + evidence + strings.Repeat("z", 700_000)
	body := []byte(`{"input":` + mustMarshalJSONString(t, prompt) + `}`)

	got := ExtractCyberPolicyAuditInput(ContentModerationProtocolOpenAIResponses, body)

	require.True(t, got.Truncated)
	require.Equal(t, len([]rune(prompt)), got.OriginalLength)
	require.Contains(t, got.Text, evidence)
	require.True(t, strings.HasPrefix(got.Text, strings.Repeat("a", 128)))
	require.True(t, strings.HasSuffix(got.Text, strings.Repeat("z", 128)))
	require.LessOrEqual(t, len([]rune(got.Text)), maxContentModerationAuditInputRunes)
}

func TestContentModerationAuditAccumulator_BoundsRetainedRunes(t *testing.T) {
	accumulator := newContentModerationAuditAccumulator()
	accumulator.Append(strings.Repeat("大", maxContentModerationAuditInputRunes*32))

	require.LessOrEqual(t, accumulator.retainedRunes(), maxContentModerationAuditRetainedRunes)
	result := accumulator.Result()
	require.True(t, result.Truncated)
	require.Equal(t, maxContentModerationAuditInputRunes*32, result.OriginalLength)
	require.Len(t, []rune(result.Text), maxContentModerationAuditInputRunes)
}

func TestContentModerationAuditAccumulator_MatchesReferenceTruncation(t *testing.T) {
	markerRunes := []rune(contentModerationAuditTruncationMarker)
	reference := func(text string) ContentModerationAuditInput {
		runes := []rune(text)
		result := ContentModerationAuditInput{OriginalLength: len(runes)}
		if len(runes) <= maxContentModerationAuditInputRunes {
			result.Text = text
			return result
		}
		remaining := maxContentModerationAuditInputRunes - len(markerRunes)
		headRunes := (remaining + 1) / 2
		tailRunes := remaining - headRunes
		result.Text = string(runes[:headRunes]) + string(markerRunes) + string(runes[len(runes)-tailRunes:])
		result.Truncated = true
		return result
	}

	for _, size := range []int{
		0,
		1,
		maxContentModerationAuditInputRunes - 1,
		maxContentModerationAuditInputRunes,
		maxContentModerationAuditInputRunes + 1,
		maxContentModerationAuditInputRunes + contentModerationAuditTailRunes + 17,
	} {
		text := strings.Repeat("界", size)
		require.Equal(t, reference(text), truncateContentModerationAuditInput(text), "size=%d", size)
	}

	accumulator := newContentModerationAuditAccumulator()
	accumulator.Append("  first\x00part  ")
	accumulator.Append(strings.Repeat("尾", maxContentModerationAuditInputRunes+1))
	want := reference("  first\uFFFDpart  \n" + strings.Repeat("尾", maxContentModerationAuditInputRunes+1))
	require.Equal(t, want, accumulator.Result())
}

func TestContentModerationInputNormalize_TracksRawAuditTruncation(t *testing.T) {
	raw := strings.Repeat("a", maxContentModerationAuditInputRunes+100) + "TAIL"
	input := ContentModerationInput{RawText: raw}

	input.Normalize()
	input.Normalize()

	require.True(t, input.RawTextTruncated)
	require.Equal(t, len([]rune(raw)), input.RawTextOriginalLength)
	require.LessOrEqual(t, len([]rune(input.RawText)), maxContentModerationAuditInputRunes)
	require.True(t, strings.HasSuffix(input.RawText, "TAIL"))
	require.Len(t, []rune(input.Text), maxModerationInputRunes)
}

func mustMarshalJSONString(t *testing.T, value string) string {
	t.Helper()
	raw, err := json.Marshal(value)
	require.NoError(t, err)
	return string(raw)
}

func TestExtractContentModerationInput_ResponsesTrailingConfigurationUpdateExtractsLatestUser(t *testing.T) {
	// Codex appends a configuration_update item after the user message of a new conversation.
	body := []byte(`{
		"model":"gpt-6.2-sol",
		"input":[
			{"type":"message","role":"developer","content":[{"type":"input_text","text":"dev instructions"}]},
			{"type":"message","role":"user","content":[{"type":"input_text","text":"# AGENTS.md instructions"}]},
			{"type":"message","role":"user","content":[{"type":"input_text","text":"blocked words"}]},
			{"type":"configuration_update","reasoning":{"effort":"high"}}
		]
	}`)

	input := ExtractContentModerationInput(ContentModerationProtocolOpenAIResponses, body)
	require.Equal(t, "blocked words", input.Text)
	require.Equal(t, "blocked words", extractContentModerationKeywordText(ContentModerationProtocolOpenAIResponses, body))
}

func TestExtractContentModerationInput_ResponsesTrailingDeveloperMessageExtractsLatestUser(t *testing.T) {
	body := []byte(`{
		"input":[
			{"type":"message","role":"user","content":[{"type":"input_text","text":"latest"}]},
			{"type":"message","role":"developer","content":[{"type":"input_text","text":"request metadata"}]}
		]
	}`)

	input := ExtractContentModerationInput(ContentModerationProtocolOpenAIResponses, body)

	require.Equal(t, "latest", input.Text)
	require.Equal(t, "latest", extractContentModerationKeywordText(ContentModerationProtocolOpenAIResponses, body))
}

func TestExtractContentModerationInput_ResponsesToolLoopWithTrailingConfigurationUpdateSkipsAudit(t *testing.T) {
	body := []byte(`{
		"input":[
			{"type":"message","role":"user","content":[{"type":"input_text","text":"run the tests"}]},
			{"type":"function_call","call_id":"call_1","name":"run_tests","arguments":"{}"},
			{"type":"function_call_output","call_id":"call_1","output":"all passed"},
			{"type":"configuration_update","reasoning":{"effort":"high"}}
		]
	}`)

	input := ExtractContentModerationInput(ContentModerationProtocolOpenAIResponses, body)

	require.Empty(t, input.Text)
	require.Empty(t, input.Images)
	require.Empty(t, extractContentModerationKeywordText(ContentModerationProtocolOpenAIResponses, body))
}

// Anthropic URL image sources are forwarded upstream unchanged (including to the
// OpenAI Responses bridge), so moderation must collect them like base64 images.
func TestExtractContentModerationInput_AnthropicURLImageSources(t *testing.T) {
	for _, tc := range []struct {
		name  string
		url   string
		image string
	}{
		{name: "https", url: "https://example.com/a.png", image: "https://example.com/a.png"},
		{name: "data_uri", url: "data:image/png;base64,QUJDRA==", image: "data:image/png;base64,QUJDRA=="},
		{name: "unsupported_scheme", url: "file:///etc/passwd"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := []byte(`{"messages":[{"role":"user","content":[{"type":"text","text":"describe"},{"type":"image","source":{"type":"url","url":"` + tc.url + `"}}]}]}`)
			input := ExtractContentModerationInput(ContentModerationProtocolAnthropicMessages, body)
			require.Equal(t, "describe", input.Text)
			if tc.image == "" {
				require.Empty(t, input.Images)
				return
			}
			require.Equal(t, []string{tc.image}, input.Images)
		})
	}
}
