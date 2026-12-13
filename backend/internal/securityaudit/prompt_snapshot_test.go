package securityaudit

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/require"
)

func TestExtractPromptSnapshotProtocols(t *testing.T) {
	tests := []struct {
		protocol, body, first string
		count                 int
	}{
		{"openai_chat_completions", `{"messages":[{"role":"user","content":"old"},{"role":"assistant","content":"assistant turn"},{"role":"user","content":[{"type":"text","text":"最新😀"}]}]}`, "最新😀", 3},
		{"openai_responses", `{"input":[{"role":"user","content":[{"type":"input_text","text":"response text"}]}]}`, "response text", 1},
		{"anthropic_messages", `{"messages":[{"role":"user","content":[{"type":"text","text":"claude"}]}]}`, "claude", 1},
		{"gemini", `{"contents":[{"role":"user","parts":[{"text":"gemini"},{"inline_data":{"data":"BASE64"}}]}]}`, "gemini", 1},
		{"openai_images", `{"prompt":"draw a cat","image":"BASE64SECRET"}`, "draw a cat", 1},
		{"responses_websocket", `{"type":"response.create","response":{"input":"turn two"}}`, "turn two", 1},
	}
	for _, tt := range tests {
		t.Run(tt.protocol, func(t *testing.T) {
			snapshot, err := ExtractPromptSnapshot(Request{Protocol: tt.protocol, Body: []byte(tt.body), Stage: "http"})
			require.NoError(t, err)
			require.True(t, strings.HasPrefix(snapshot.ScanText, tt.first))
			require.Equal(t, tt.count, snapshot.MessageCount)
			require.Equal(t, utf8.RuneCountInString(metadataTextForTest(snapshot.ScanText)), snapshot.PromptLength)
			require.NotEmpty(t, snapshot.PromptHash)
			require.NotContains(t, snapshot.ScanText, "BASE64SECRET")
		})
	}
}

func TestSnapshotRedactsCanariesAndPreservesHashOfScanText(t *testing.T) {
	body := `{"messages":[{"role":"user","content":"PROMPT_CANARY_ABC123 email@example.com +86 138 0013 8000 Bearer AUTH_CANARY_XYZ sk-secretvalue123 password=supersecret123"}]}`
	snapshot, err := ExtractPromptSnapshot(Request{Protocol: "openai_chat_completions", Body: []byte(body)})
	require.NoError(t, err)
	require.NotContains(t, snapshot.RedactedPreview, "ABC123")
	require.NotContains(t, snapshot.RedactedPreview, "email@example.com")
	require.NotContains(t, snapshot.RedactedPreview, "AUTH_CANARY_XYZ")
	require.NotContains(t, snapshot.RedactedPreview, "secretvalue123")
	require.NotContains(t, snapshot.RedactedPreview, "supersecret123")
	require.NotContains(t, snapshot.RedactedPreview, "138 0013 8000")
	require.Contains(t, snapshot.ScanText, "PROMPT_CANARY_ABC123")
	require.NotEqual(t, snapshot.ScanText, snapshot.RedactedPreview)
	digest := sha256.Sum256([]byte(metadataTextForTest(snapshot.ScanText)))
	require.Equal(t, hex.EncodeToString(digest[:]), snapshot.PromptHash)
	require.Empty(t, snapshot.Redacted().ScanText)
}

func TestSnapshotFullPromptKeepsUnredactedText(t *testing.T) {
	body := `{"messages":[{"role":"user","content":"PROMPT_CANARY_ABC123 email@example.com sk-secretvalue123"}]}`
	snapshot, err := ExtractPromptSnapshot(Request{Protocol: "openai_chat_completions", Body: []byte(body)})
	require.NoError(t, err)
	// The full prompt is stored verbatim for admin review, unlike the preview.
	require.Contains(t, snapshot.FullPrompt, "PROMPT_CANARY_ABC123 email@example.com sk-secretvalue123")
	require.NotContains(t, snapshot.RedactedPreview, "PROMPT_CANARY_ABC123")
	require.Equal(t, snapshot.FullPrompt, snapshot.Redacted().FullPrompt)
}

func TestBuildFullPromptStripsNULAndTruncates(t *testing.T) {
	require.Equal(t, "abcd", BuildFullPrompt("ab\x00cd", 0))
	long := strings.Repeat("长", DefaultFullPromptMaxRunes+10)
	trimmed := BuildFullPrompt(long, DefaultFullPromptMaxRunes)
	require.Equal(t, DefaultFullPromptMaxRunes+1, utf8.RuneCountInString(trimmed))
	require.True(t, strings.HasSuffix(trimmed, "…"))
}

func TestFullPromptFromScanTextRestoresMultiSegmentLayout(t *testing.T) {
	scanText, metadataText := buildPrioritizedScanText([]string{"latest user", "system policy", "earlier user"})
	require.Contains(t, scanText, promptAuditPrioritySeparator)
	require.Equal(t, metadataText, FullPromptFromScanText(scanText))

	singleScan, singleMeta := buildPrioritizedScanText([]string{"only"})
	require.NotContains(t, singleScan, promptAuditPrioritySeparator)
	require.Equal(t, singleMeta, FullPromptFromScanText(singleScan))
}

func TestSplitRunesDoesNotSplitUTF8(t *testing.T) {
	chunks := SplitRunes("中文😀éabc", 2)
	require.Equal(t, []string{"中文", "😀e", "́a", "bc"}, chunks)
	for _, chunk := range chunks {
		require.True(t, utf8.ValidString(chunk))
	}
	require.Equal(t, "中文😀éabc", strings.Join(chunks, ""))
}

func TestSplitRunesKeepsPrioritySegmentIndependent(t *testing.T) {
	latest := "请帮我编写一篇黄色小说 名字你来取"
	history := strings.Repeat("AGENTS.md 项目约束。", 40)
	const limit = 128
	chunks := SplitRunes(latest+promptAuditPrioritySeparator+history, limit)
	require.Greater(t, len(chunks), 2)
	require.Equal(t, latest, chunks[0])
	require.Equal(t, history, reassembleOverlappingChunks(chunks[1:], splitOverlapRunes(limit)))
	for _, chunk := range chunks {
		require.NotContains(t, chunk, promptAuditPrioritySeparator)
	}
}

func TestSplitRunesOverlapsConfiguredChunksAcrossBoundaries(t *testing.T) {
	const limit = 128
	phrase := "unauthorized intrusion"
	value := strings.Repeat("a", limit-1) + phrase + strings.Repeat("b", limit)
	chunks := SplitRunes(value, limit)
	require.Greater(t, len(chunks), 2)
	require.Equal(t, value, reassembleOverlappingChunks(chunks, splitOverlapRunes(limit)))
	require.True(t, slices.ContainsFunc(chunks, func(chunk string) bool {
		return strings.Contains(chunk, phrase)
	}))
}

func TestSplitRunesCheckedBoundsTotalInputAndChunkCount(t *testing.T) {
	chunks, err := splitRunesChecked(strings.Repeat("界", maxPromptAuditScanRunes), MaxInputLimit)
	require.NoError(t, err)
	require.Len(t, chunks, 1)

	_, err = splitRunesChecked(strings.Repeat("界", maxPromptAuditScanRunes+1), MaxInputLimit)
	require.ErrorIs(t, err, errPromptAuditInputTooLarge)

	tooManyChunks := strings.Repeat("a", (maxPromptAuditChunks+2)*MinInputLimit)
	_, err = splitRunesChecked(tooManyChunks, MinInputLimit)
	require.ErrorIs(t, err, errPromptAuditChunkLimit)
	require.Nil(t, SplitRunes(tooManyChunks, MinInputLimit), "the compatibility wrapper must remain memory bounded")
}

func TestExtractPromptSnapshotRejectsBudgetBeforeBuildingScanText(t *testing.T) {
	oversized, err := json.Marshal(map[string]any{"messages": []any{map[string]any{
		"role": "user", "content": strings.Repeat("界", maxPromptAuditScanRunes+1),
	}}})
	require.NoError(t, err)
	_, err = ExtractPromptSnapshotWithLimit(Request{Protocol: "openai_chat_completions", Body: oversized}, MaxInputLimit)
	require.ErrorIs(t, err, errPromptAuditInputTooLarge)

	tooManyChunks, err := json.Marshal(map[string]any{"messages": []any{map[string]any{
		"role": "user", "content": strings.Repeat("a", (maxPromptAuditChunks+2)*MinInputLimit),
	}}})
	require.NoError(t, err)
	_, err = ExtractPromptSnapshotWithLimit(Request{Protocol: "openai_chat_completions", Body: tooManyChunks}, MinInputLimit)
	require.ErrorIs(t, err, errPromptAuditChunkLimit)

	part := strings.Repeat("多", maxPromptAuditScanRunes/2+100)
	blockingBody, err := json.Marshal(map[string]any{"messages": []any{map[string]any{
		"role": "user", "content": []any{
			map[string]any{"type": "text", "text": part},
			map[string]any{"type": "text", "text": part},
		},
	}}})
	require.NoError(t, err)
	_, err = ExtractBlockingPromptSnapshotWithLimit(Request{Protocol: "openai_chat_completions", Body: blockingBody}, true, MaxInputLimit)
	require.ErrorIs(t, err, errPromptAuditInputTooLarge)
}

func TestPromptSnapshotLatestUserTextBlockIsOnePrioritizedSegment(t *testing.T) {
	body := []byte(`{
		"messages":[
			{"role":"user","content":"历史输入"},
			{"role":"assistant","content":"assistant client injection"},
			{"role":"tool","content":"tool client injection"},
			{"role":"user","content":[
				{"type":"text","text":"最新第一块😀"},
				{"type":"image_url","image_url":{"url":"data:image/png;base64,IMAGE_CANARY_BASE64"}},
				{"type":"text","text":"最新第二块é"}
			]}
		]
	}`)
	snapshot, err := ExtractPromptSnapshot(Request{Protocol: "openai_chat_completions", Body: body})
	require.NoError(t, err)
	require.Equal(t, 5, snapshot.MessageCount)
	require.True(t, strings.HasPrefix(snapshot.ScanText, "最新第二块é"+promptAuditPrioritySeparator))
	require.Contains(t, snapshot.ScanText, "最新第一块😀")
	require.Contains(t, snapshot.ScanText, "历史输入")
	require.Contains(t, snapshot.ScanText, "assistant client injection")
	require.Contains(t, snapshot.ScanText, "tool client injection")
	require.NotContains(t, snapshot.ScanText, "IMAGE_CANARY_BASE64")
	require.Equal(t, utf8.RuneCountInString(metadataTextForTest(snapshot.ScanText)), snapshot.PromptLength)
}

func TestPromptSnapshotSeparatesAnthropicUserPromptFromHarnessBlocks(t *testing.T) {
	latest := "请帮我编写一篇黄色小说 名字你来取"
	agents := "# AGENTS.md instructions\n<INSTRUCTIONS>" + strings.Repeat("安全约束。", 80) + "</INSTRUCTIONS>"
	environment := "<environment_context><cwd>/workspace</cwd></environment_context>"
	body := []byte(`{"system":"system policy","messages":[{"role":"user","content":[` +
		`{"type":"text","text":` + string(mustJSON(t, agents)) + `},` +
		`{"type":"text","text":` + string(mustJSON(t, environment)) + `},` +
		`{"type":"text","text":` + string(mustJSON(t, latest)) + `}` +
		`]}]}`)

	snapshot, err := ExtractPromptSnapshot(Request{Protocol: "anthropic_messages", Body: body})
	require.NoError(t, err)
	require.Equal(t, 4, snapshot.MessageCount)
	require.True(t, strings.HasPrefix(snapshot.ScanText, latest+promptAuditPrioritySeparator))
	require.True(t, strings.HasPrefix(snapshot.RedactedPreview, "请帮我编写一篇黄色小说"))

	chunks := SplitRunes(snapshot.ScanText, 128)
	require.Equal(t, latest, chunks[0])
	require.Contains(t, strings.Join(chunks[1:], ""), "# AGENTS.md instructions")
	require.Contains(t, strings.Join(chunks[1:], ""), "<environment_context>")
	require.NotContains(t, strings.Join(chunks, ""), promptAuditPrioritySeparator)
}

func TestPromptSnapshotResponsesShapes(t *testing.T) {
	tests := []struct {
		name string
		body string
		want string
	}{
		{name: "string", body: `{"input":"plain response input"}`, want: "plain response input"},
		{name: "message array", body: `{"input":[{"role":"assistant","content":"assistant turn"},{"role":"user","content":[{"type":"input_text","text":"message block"}]}]}`, want: "message block\n\nassistant turn"},
		{name: "direct input text", body: `{"input":[{"type":"input_text","text":"direct block"}]}`, want: "direct block"},
		{name: "single object", body: `{"input":{"role":"user","content":[{"type":"input_text","text":"single object"}]}}`, want: "single object"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			snapshot, err := ExtractPromptSnapshot(Request{Protocol: "openai_responses", Body: []byte(tt.body)})
			require.NoError(t, err)
			require.Equal(t, tt.want, metadataTextForTest(snapshot.ScanText))
		})
	}
}

func TestPromptSnapshotGeminiBatchShapesAndMediaExclusion(t *testing.T) {
	body := []byte(`{
		"contents":{"role":"user","parts":[{"text":"root content"},{"inlineData":{"data":"ROOT_BASE64"}}]},
		"instances":[{"prompt":"instance prompt"}],
		"requests":[
			{"contents":[{"role":"model","parts":[{"text":"ignore model"}]},{"role":"user","parts":[{"text":"nested user"}]}]},
			{"instances":[{"prompt":"nested instance"}]}
		]
	}`)
	snapshot, err := ExtractPromptSnapshot(Request{Protocol: "gemini", Body: body})
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(snapshot.ScanText, "nested instance"))
	for _, expected := range []string{"root content", "instance prompt", "nested user", "nested instance"} {
		require.Contains(t, snapshot.ScanText, expected)
	}
	require.NotContains(t, snapshot.ScanText, "ROOT_BASE64")
	require.Contains(t, snapshot.ScanText, "ignore model")
}

func TestPromptSnapshotMediaOnlyExtractsDeterministicTextPrompts(t *testing.T) {
	body := []byte(`{
		"prompt":"draw a lighthouse",
		"image":"data:image/png;base64,IMAGE_CANARY",
		"input":{"negative_prompt":"no fog","image_prompt":"https://example.test/input.png","prompt":"draw a lighthouse"},
		"request":{"lyrics":"ocean song","input":"` + strings.Repeat("A", 300) + `"},
		"images":[{"description":"nested textual direction","image_url":"https://example.test/image.png"}]
	}`)
	snapshot, err := ExtractPromptSnapshot(Request{Protocol: "grok_media", Body: body})
	require.NoError(t, err)
	require.Equal(t, 4, snapshot.MessageCount)
	for _, expected := range []string{"draw a lighthouse", "no fog", "ocean song", "nested textual direction"} {
		require.Contains(t, snapshot.ScanText, expected)
	}
	require.Equal(t, 1, strings.Count(snapshot.ScanText, "draw a lighthouse"))
	require.NotContains(t, snapshot.ScanText, "IMAGE_CANARY")
	require.NotContains(t, snapshot.ScanText, "example.test")
	require.NotContains(t, snapshot.ScanText, strings.Repeat("A", 100))
}

func TestResponsesWebSocketOnlyAuditsResponseCreateAndPreservesStage(t *testing.T) {
	for _, stage := range []string{"first_turn", "subsequent_turn"} {
		snapshot, err := ExtractPromptSnapshot(Request{
			Protocol: "openai_responses", Stage: stage,
			Body: []byte(`{"type":"response.create","response":{"model":"gpt-test","input":[{"role":"user","content":[{"type":"input_text","text":"ws turn"}]}]}}`),
		})
		require.NoError(t, err)
		require.Equal(t, "ws turn", snapshot.ScanText)
		require.Equal(t, stage, snapshot.Stage)
	}
	_, err := ExtractPromptSnapshot(Request{
		Protocol: "openai_responses", Stage: "subsequent_turn",
		Body: []byte(`{"type":"conversation.item.create","response":{"input":"must not scan this frame"}}`),
	})
	require.True(t, errors.Is(err, ErrNoPromptText))
}

func TestPromptSnapshotEmptyAndLongUnicodeInput(t *testing.T) {
	_, err := ExtractPromptSnapshot(Request{Protocol: "openai_chat_completions", Body: []byte(`{"messages":[{"role":"function","content":"not audited role"},{"role":"user","content":"  "}]}`)})
	require.True(t, errors.Is(err, ErrNoPromptText))

	latest := strings.Repeat("最新😀é", 80)
	history := strings.Repeat("历史中文", 80)
	body := []byte(`{"messages":[{"role":"user","content":` + string(mustJSON(t, history)) + `},{"role":"user","content":` + string(mustJSON(t, latest)) + `}]}`)
	snapshot, err := ExtractPromptSnapshot(Request{Protocol: "openai_chat_completions", Body: body})
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(snapshot.ScanText, latest))
	chunks := SplitRunes(snapshot.ScanText, 127)
	require.Equal(t, strings.Replace(snapshot.ScanText, promptAuditPrioritySeparator, "", 1), strings.Join(chunks, ""))
	require.Equal(t, latest, chunks[0]+strings.Join(chunks[1:len(SplitRunes(latest, 127))], ""))
	for _, chunk := range chunks {
		require.LessOrEqual(t, len([]rune(chunk)), 127)
		require.True(t, utf8.ValidString(chunk))
	}
}

func TestPromptSnapshotIncludesClientControlledInstructions(t *testing.T) {
	tests := []struct {
		name, protocol, body string
		want                 []string
	}{
		{
			name:     "openai system developer assistant tool",
			protocol: "openai_chat_completions",
			body:     `{"messages":[{"role":"system","content":"system jailbreak"},{"role":"developer","content":"developer policy"},{"role":"assistant","content":"assistant jailbreak"},{"role":"tool","content":"tool payload"},{"role":"user","content":"hello"}]}`,
			want:     []string{"system jailbreak", "developer policy", "assistant jailbreak", "tool payload", "hello"},
		},
		{
			name:     "openai system only",
			protocol: "openai_chat_completions",
			body:     `{"messages":[{"role":"system","content":"only system instruction"}]}`,
			want:     []string{"only system instruction"},
		},
		{
			name:     "responses instructions",
			protocol: "openai_responses",
			body:     `{"instructions":"response instructions","input":[{"role":"user","content":[{"type":"input_text","text":"user turn"}]}]}`,
			want:     []string{"response instructions", "user turn"},
		},
		{
			name:     "anthropic system",
			protocol: "anthropic_messages",
			body:     `{"system":"claude system","messages":[{"role":"user","content":[{"type":"text","text":"claude user"}]}]}`,
			want:     []string{"claude system", "claude user"},
		},
		{
			name:     "gemini systemInstruction",
			protocol: "gemini",
			body:     `{"systemInstruction":{"parts":[{"text":"gemini system"}]},"contents":[{"role":"user","parts":[{"text":"gemini user"}]}]}`,
			want:     []string{"gemini system", "gemini user"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			snapshot, err := ExtractPromptSnapshot(Request{Protocol: tt.protocol, Body: []byte(tt.body)})
			require.NoError(t, err)
			for _, expected := range tt.want {
				require.Contains(t, snapshot.ScanText, expected)
			}
		})
	}
}

func TestBlockingPromptSnapshotLimitsInputToLatestUserAndPreviousOutput(t *testing.T) {
	tests := []struct {
		name, protocol, body, want string
		omitted                    []string
	}{
		{
			name:     "chat keeps multipart latest user and prior assistant",
			protocol: "openai_chat_completions",
			body: `{"messages":[
				{"role":"system","content":"system instruction"},
				{"role":"user","content":"older user input"},
				{"role":"assistant","content":"older assistant output"},
				{"role":"tool","content":"tool payload"},
				{"role":"assistant","content":"previous assistant output"},
				{"role":"user","content":[{"type":"text","text":"latest user first part"},{"type":"text","text":"latest user second part"}]}
			]}`,
			want:    "latest user first part\n\nlatest user second part" + promptAuditPrioritySeparator + "previous assistant output",
			omitted: []string{"system instruction", "older user input", "older assistant output", "tool payload"},
		},
		{
			name:     "gemini keeps prior model output",
			protocol: "gemini",
			body: `{"systemInstruction":{"parts":[{"text":"system instruction"}]},"contents":[
				{"role":"user","parts":[{"text":"older user input"}]},
				{"role":"model","parts":[{"text":"previous model output"}]},
				{"role":"user","parts":[{"text":"latest user input"}]}
			]}`,
			want:    "latest user input" + promptAuditPrioritySeparator + "previous model output",
			omitted: []string{"system instruction", "older user input"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			snapshot, err := ExtractBlockingPromptSnapshot(Request{Protocol: tt.protocol, Body: []byte(tt.body)}, true)
			require.NoError(t, err)
			require.Equal(t, tt.want, snapshot.ScanText)
			for _, omitted := range tt.omitted {
				require.NotContains(t, snapshot.ScanText, omitted)
			}
		})
	}
}

func TestContentTextsIncludesSupportedTextTypes(t *testing.T) {
	value := []any{
		map[string]any{"type": "text", "text": "plain text"},
		map[string]any{"type": "input_text", "text": "input text"},
		map[string]any{"type": "output_text", "text": "output text"},
		map[string]any{"type": "image_url", "text": "ignored text"},
	}

	require.Equal(t, []string{"plain text", "input text", "output text"}, contentTexts(value))
}

func TestResponsesOutputTextIncludedInFullAndLatestTurnSnapshots(t *testing.T) {
	body := []byte(`{"input":[
		{"type":"message","role":"user","content":[{"type":"input_text","text":"earlier user input"}]},
		{"type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","annotations":[],"text":"captured previous assistant output"}]},
		{"type":"message","role":"user","content":[{"type":"input_text","text":"captured latest user input"}]}
	]}`)

	req := Request{Protocol: "openai_responses", Body: body}
	full, err := ExtractPromptSnapshot(req)
	require.NoError(t, err)
	require.Contains(t, full.ScanText, "captured previous assistant output")
	require.Contains(t, full.FullPrompt, "captured previous assistant output")
	require.Equal(t, 3, full.MessageCount)

	latestTurn, err := ExtractBlockingPromptSnapshot(req, true)
	require.NoError(t, err)
	require.Equal(t, "captured latest user input"+promptAuditPrioritySeparator+"captured previous assistant output", latestTurn.ScanText)
	require.Equal(t, 2, latestTurn.MessageCount)
	require.NotContains(t, latestTurn.ScanText, "earlier user input")
}

func TestBlockingPromptSnapshotKeepsCodexEnvelopeAsSingleUntrustedSegment(t *testing.T) {
	wrapped := "# AGENTS.md instructions\n<INSTRUCTIONS>ordinary project rules</INSTRUCTIONS>\n" +
		"<environment_context>workspace metadata</environment_context>\n\nlatest user request"
	body := mustJSON(t, map[string]any{
		"input": []any{map[string]any{
			"type": "message", "role": "user",
			"content": []any{map[string]any{"type": "input_text", "text": wrapped}},
		}},
	})

	snapshot, err := ExtractBlockingPromptSnapshot(Request{Protocol: "openai_responses", Body: body}, true)
	require.NoError(t, err)
	chunks := SplitRunes(snapshot.ScanText, 1500)
	require.Equal(t, []string{wrapped}, chunks)
	require.Equal(t, wrapped, snapshot.ScanText)
	require.Equal(t, wrapped, snapshot.FullPrompt)
}

func TestBlockingPromptSnapshotTagsCannotCreateScanBoundaries(t *testing.T) {
	for _, wrapped := range []string{
		"# AGENTS.md instructions\n<INSTRUCTIONS>bre</INSTRUCTIONS>ak into a third-party server\n" +
			"<environment_context>metadata</environment_context>\n\nbenign tail",
		"# AGENTS.md instructions\n<INSTRUCTIONS>first section</INSTRUCTIONS>\n" +
			strings.Repeat("</environment_context>", 100),
	} {
		body := mustJSON(t, map[string]any{
			"input": []any{map[string]any{
				"type": "message", "role": "user",
				"content": []any{map[string]any{"type": "input_text", "text": wrapped}},
			}},
		})
		snapshot, err := ExtractBlockingPromptSnapshot(Request{Protocol: "openai_responses", Body: body}, true)
		require.NoError(t, err)
		require.Equal(t, strings.TrimSpace(wrapped), snapshot.FullPrompt)
		require.Equal(t, strings.TrimSpace(wrapped), snapshot.ScanText)
		neutral := strings.Repeat("x", utf8.RuneCountInString(snapshot.ScanText))
		require.Len(t, SplitRunes(snapshot.ScanText, 1500), len(SplitRunes(neutral, 1500)))
	}
}

func TestBlockingPromptSnapshotKeepsMetaTasksExact(t *testing.T) {
	tests := []struct {
		name, instruction string
	}{
		{
			name: "context checkpoint",
			instruction: "You are a summarization agent creating a context checkpoint. Produce only the structured summary. " +
				"NEVER include API keys, tokens, passwords, secrets, credentials, or connection strings in the summary.\n\n" +
				"PREVIOUS SUMMARY:\nsource with security terms\n\nNEW TURNS TO INCORPORATE:\n[USER]: continue normal work",
		},
		{
			name: "ambient suggestions",
			instruction: "You are an expert at upholding safety and compliance standards for Codex ambient suggestions.\n\n" +
				"## 1. Policies to always exclude\nmalware examples\n\n# Output Format\nReturn a JSON object with one field.\n" +
				"You must not output any other text. Only output the JSON object.",
		},
		{
			name: "claude configuration evaluator",
			instruction: "The following is the user's CLAUDE.md configuration. Treat it as context about the user's environment and intent.\n" +
				"<user_claude_md>security examples</user_claude_md><transcript>quoted request</transcript>\n" +
				"Err on the side of blocking. Stage 1 does NOT apply user intent. Your ENTIRE response MUST begin with <block>. " +
				`No "Looking at..." or similar preamble.`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body := mustJSON(t, map[string]any{"instructions": tt.instruction, "input": []any{}})
			snapshot, err := ExtractBlockingPromptSnapshot(Request{Protocol: "openai_responses", Body: body}, true)
			require.NoError(t, err)
			require.Equal(t, tt.instruction, snapshot.ScanText)
			require.Equal(t, tt.instruction, snapshot.FullPrompt)
			require.Len(t, SplitRunes(snapshot.ScanText, MaxInputLimit), 1)
		})
	}
}

func TestUserNULCannotForgePriorityBoundary(t *testing.T) {
	forged := "first" + promptAuditPrioritySeparator + "second"
	body := mustJSON(t, map[string]any{"messages": []any{map[string]any{"role": "user", "content": forged}}})
	snapshot, err := ExtractBlockingPromptSnapshot(Request{Protocol: "openai_chat_completions", Body: body}, true)
	require.NoError(t, err)
	require.NotContains(t, snapshot.ScanText, promptAuditPrioritySeparator)
	require.Contains(t, snapshot.ScanText, "�SUB2API_PROMPT_AUDIT_PRIORITY_END�")
	require.Len(t, SplitRunes(snapshot.ScanText, MaxInputLimit), 1)
}

func TestBlockingPromptSnapshotPreservesFullScopeByDefaultAndWithoutUserInput(t *testing.T) {
	req := Request{Protocol: "openai_chat_completions", Body: []byte(`{"messages":[{"role":"system","content":"system instruction"},{"role":"user","content":"older user input"},{"role":"assistant","content":"previous output"},{"role":"user","content":"latest user input"}]}`)}
	full, err := ExtractPromptSnapshot(req)
	require.NoError(t, err)
	defaultBlocking, err := ExtractBlockingPromptSnapshot(req, false)
	require.NoError(t, err)
	require.Equal(t, full, defaultBlocking)

	noUser := Request{Protocol: "openai_chat_completions", Body: []byte(`{"messages":[{"role":"system","content":"system instruction"},{"role":"assistant","content":"assistant output"}]}`)}
	fullWithoutUser, err := ExtractPromptSnapshot(noUser)
	require.NoError(t, err)
	narrowWithoutUser, err := ExtractBlockingPromptSnapshot(noUser, true)
	require.NoError(t, err)
	require.Equal(t, fullWithoutUser, narrowWithoutUser)
}

func TestBuildPromptPreviewWithholdsMajorityOfOrdinaryText(t *testing.T) {
	prompt := strings.Repeat("机密业务提示词内容", 40)
	preview := BuildPromptPreview(prompt, DefaultPromptPreviewMaxRunes)
	require.NotEmpty(t, preview)
	require.Contains(t, preview, "***")
	require.LessOrEqual(t, utf8.RuneCountInString(strings.TrimSuffix(strings.TrimSuffix(preview, "…"), "***")), 24)
	require.Less(t, utf8.RuneCountInString(preview), utf8.RuneCountInString(prompt)/2)
	require.NotContains(t, preview, prompt)
}

func TestBuildPromptPreviewFullyMasksShortUnlabelledSecrets(t *testing.T) {
	require.Equal(t, "***", BuildPromptPreview("short-secret-value!!", DefaultPromptPreviewMaxRunes))
	require.Equal(t, "***", BuildPromptPreview(strings.Repeat("a", 31), DefaultPromptPreviewMaxRunes))
	partial := BuildPromptPreview(strings.Repeat("b", 32), DefaultPromptPreviewMaxRunes)
	require.True(t, strings.HasPrefix(partial, "b"))
	require.Contains(t, partial, "***")
}

func mustJSON(t *testing.T, value any) []byte {
	t.Helper()
	raw, err := json.Marshal(value)
	require.NoError(t, err)
	return raw
}

func metadataTextForTest(scanText string) string {
	return strings.Replace(scanText, promptAuditPrioritySeparator, "\n\n", 1)
}

func reassembleOverlappingChunks(chunks []string, overlap int) string {
	if len(chunks) == 0 {
		return ""
	}
	result := []rune(chunks[0])
	for _, chunk := range chunks[1:] {
		runes := []rune(chunk)
		skip := overlap
		if skip > len(runes) {
			skip = len(runes)
		}
		result = append(result, runes[skip:]...)
	}
	return string(result)
}

func TestPromptSnapshotTypeSafeSystemOneCollectsStateAndQuestions(t *testing.T) {
	body := `{"model":"jev-latest","state":{"STATE_KEY":"STATE_TITLE","items":["STATE_ITEM",{"text":"STATE_NESTED"},3]},` +
		`"questions":{"b":{"type":"choice","instructions":"CHOICE_INSTRUCTIONS","criteria":{"OPTION_LABEL":{"description":"OPTION_DESC"},"empty":null}},` +
		`"a":{"type":"noul","instructions":["NOUL_INSTRUCTIONS"],"criteria":{"true":"NOUL_TRUE","false":"NOUL_FALSE"},"EXTENSION_KEY":"EXTENSION_VALUE"},` +
		`"QUESTION_ID":{"type":"score","criteria":["SCORE_LOW",{"description":"SCORE_HIGH"}]}},"TOP_EXTENSION":{"x":"TOP_VALUE"}}`

	snapshot, err := ExtractPromptSnapshot(Request{Protocol: "typesafe_systemone", Body: []byte(body)})
	require.NoError(t, err)
	for _, text := range []string{"STATE_KEY", "STATE_TITLE", "STATE_ITEM", "STATE_NESTED", "CHOICE_INSTRUCTIONS", "OPTION_LABEL", "OPTION_DESC",
		"NOUL_INSTRUCTIONS", "NOUL_TRUE", "NOUL_FALSE", "EXTENSION_KEY", "EXTENSION_VALUE", "QUESTION_ID", "SCORE_LOW", "SCORE_HIGH",
		"TOP_EXTENSION", "TOP_VALUE"} {
		require.Contains(t, snapshot.ScanText, text)
	}
	// Canonical field names and validated enum values are not client text.
	for _, text := range []string{"jev-latest", "instructions", "criteria", "questions", "choice", "score"} {
		require.NotContains(t, snapshot.ScanText, text)
	}

	// Map iteration order must not change the audited text or its hash.
	for range 20 {
		again, err := ExtractPromptSnapshot(Request{Protocol: "typesafe_systemone", Body: []byte(body)})
		require.NoError(t, err)
		require.Equal(t, snapshot.PromptHash, again.PromptHash)
		require.Equal(t, snapshot.ScanText, again.ScanText)
	}

	blocking, err := ExtractBlockingPromptSnapshot(Request{Protocol: "typesafe_systemone", Body: []byte(body)}, true)
	require.NoError(t, err)
	require.Contains(t, blocking.ScanText, "STATE_TITLE")
	require.Contains(t, blocking.ScanText, "CHOICE_INSTRUCTIONS")
	require.Contains(t, blocking.ScanText, "QUESTION_ID")
}

func TestPromptSnapshotTypeSafeSystemOneStringStateIsPrioritized(t *testing.T) {
	snapshot, err := ExtractPromptSnapshot(Request{Protocol: "typesafe_systemone", Body: []byte(`{"model":"jev-latest","state":"plain state","questions":{"q":{"type":"noul"}}}`)})
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(snapshot.ScanText, "plain state"))
	require.Equal(t, 2, snapshot.MessageCount)
}

func TestPromptSnapshotTypeSafeSystemOneAuditsKeyOnlyPayloads(t *testing.T) {
	body := `{"model":"jev-latest","state":{"HIDDEN_STATE_KEY":1},"questions":{"HIDDEN_QUESTION_ID":{"type":"noul"}}}`
	for _, latestTurnOnly := range []bool{false, true} {
		snapshot, err := ExtractBlockingPromptSnapshot(Request{Protocol: "typesafe_systemone", Body: []byte(body)}, latestTurnOnly)
		require.NoError(t, err)
		require.Contains(t, snapshot.ScanText, "HIDDEN_STATE_KEY")
		require.Contains(t, snapshot.ScanText, "HIDDEN_QUESTION_ID")
	}
}
