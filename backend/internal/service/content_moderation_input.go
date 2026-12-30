package service

import (
	"bytes"
	"crypto/rand"
	"fmt"
	"math/big"
	"strings"
	"unicode/utf8"

	"github.com/tidwall/gjson"
)

type ContentModerationAuditInput struct {
	Text             string
	Truncated        bool
	OriginalLength   int
	ConversationJSON string
	FullText         string
}

const (
	contentModerationAuditTruncationMarker      = "\n...[content truncated]...\n"
	contentModerationAuditBodyTooLargeMarker    = "[raw prompt omitted: request body exceeded the 8 MiB audit extraction limit]"
	maxContentModerationAuditBodyBytes          = 8 << 20
	contentModerationAuditTruncationMarkerRunes = len(contentModerationAuditTruncationMarker)
	contentModerationAuditRemainingRunes        = maxContentModerationAuditInputRunes - contentModerationAuditTruncationMarkerRunes
	contentModerationAuditHeadRunes             = (contentModerationAuditRemainingRunes + 1) / 2
	contentModerationAuditTailRunes             = contentModerationAuditRemainingRunes - contentModerationAuditHeadRunes
	contentModerationAuditMiddleRunes           = maxContentModerationAuditInputRunes / 3
	maxContentModerationAuditRetainedRunes      = maxContentModerationAuditInputRunes + contentModerationAuditTailRunes + contentModerationAuditMiddleRunes
)

// contentModerationAuditAccumulator retains only the bounded segments needed
// for the persisted audit value. This keeps large blocked requests from
// creating an additional body-sized joined string and []rune allocation.
type contentModerationAuditAccumulator struct {
	prefix     []rune
	tail       []rune
	tailStart  int
	middle     []rune
	middleSpan int
	totalRunes int
	partCount  int
}

func newContentModerationAuditAccumulator() *contentModerationAuditAccumulator {
	return &contentModerationAuditAccumulator{}
}

func (a *contentModerationAuditAccumulator) Append(text string) {
	if strings.TrimSpace(text) == "" {
		return
	}
	textRunes := utf8.RuneCountInString(text)
	// A very large individual prompt can place the triggering text far from both
	// ends. Retain a bounded window around the middle of the largest such part in
	// addition to the normal head/tail snapshot.
	if textRunes > maxContentModerationAuditInputRunes*2 && textRunes > a.middleSpan {
		a.middle = centeredRuneWindow(text, textRunes, contentModerationAuditMiddleRunes)
		a.middleSpan = textRunes
	}
	if a.partCount > 0 {
		a.appendString("\n", false)
	}
	a.appendString(text, true)
	a.partCount++
}

func centeredRuneWindow(text string, runeCount, size int) []rune {
	if size <= 0 || runeCount <= 0 {
		return nil
	}
	if size > runeCount {
		size = runeCount
	}
	start := (runeCount - size) / 2
	window := make([]rune, 0, size)
	index := 0
	for _, r := range text {
		if index >= start && len(window) < size {
			if r == '\x00' {
				r = '\uFFFD'
			}
			window = append(window, r)
		}
		if len(window) == size {
			break
		}
		index++
	}
	return window
}

func (a *contentModerationAuditAccumulator) appendString(text string, replaceNUL bool) {
	for _, r := range text {
		if replaceNUL && r == '\x00' {
			r = '\uFFFD'
		}
		a.appendRune(r)
	}
}

func (a *contentModerationAuditAccumulator) appendRune(r rune) {
	a.totalRunes++
	if len(a.prefix) < maxContentModerationAuditInputRunes {
		a.prefix = append(a.prefix, r)
		return
	}

	if a.tail == nil {
		a.tail = make([]rune, contentModerationAuditTailRunes)
		copy(a.tail, a.prefix[len(a.prefix)-contentModerationAuditTailRunes:])
	}
	a.tail[a.tailStart] = r
	a.tailStart = (a.tailStart + 1) % len(a.tail)
}

func (a *contentModerationAuditAccumulator) retainedRunes() int {
	return len(a.prefix) + len(a.tail) + len(a.middle)
}

func (a *contentModerationAuditAccumulator) Result() ContentModerationAuditInput {
	result := ContentModerationAuditInput{OriginalLength: a.totalRunes}
	if a.totalRunes <= maxContentModerationAuditInputRunes {
		result.Text = string(a.prefix)
		return result
	}

	tail := make([]rune, 0, len(a.tail))
	tail = append(tail, a.tail[a.tailStart:]...)
	tail = append(tail, a.tail[:a.tailStart]...)
	if len(a.middle) > 0 {
		remaining := maxContentModerationAuditInputRunes - 2*contentModerationAuditTruncationMarkerRunes
		headRunes := remaining / 3
		middleRunes := remaining / 3
		tailRunes := remaining - headRunes - middleRunes
		if middleRunes > len(a.middle) {
			middleRunes = len(a.middle)
		}
		result.Text = string(a.prefix[:headRunes]) + contentModerationAuditTruncationMarker +
			string(a.middle[:middleRunes]) + contentModerationAuditTruncationMarker +
			string(tail[len(tail)-tailRunes:])
		result.Truncated = true
		return result
	}
	result.Text = string(a.prefix[:contentModerationAuditHeadRunes]) + contentModerationAuditTruncationMarker + string(tail)
	result.Truncated = true
	return result
}

// ExtractCyberPolicyAuditInput is kept separate from normal moderation input
// extraction because tool continuations are intentionally skipped by the
// normal moderation path.
func ExtractCyberPolicyAuditInput(protocol string, body []byte) ContentModerationAuditInput {
	result := extractCyberPolicyAuditPreview(protocol, body)
	// Preserve the ingress payload independently of preview/parser limits. The
	// immutable copy also survives WebSocket buffer reuse until a cyber event.
	result.FullText = string(body)
	return result
}

func extractCyberPolicyAuditPreview(protocol string, body []byte) ContentModerationAuditInput {
	if len(body) == 0 {
		return ContentModerationAuditInput{}
	}
	if len(body) > maxContentModerationAuditBodyBytes {
		// gjson.GetBytes intentionally copies a selected JSON value. Refuse to
		// select from very large request bodies so a cyber response cannot cause
		// an additional 64-256 MiB allocation after the upstream call. The body
		// remains bounded by the gateway. OriginalLength is the request byte count
		// in this explicit omission case; the exact prompt rune count is unknown.
		return ContentModerationAuditInput{
			Text:           contentModerationAuditBodyTooLargeMarker,
			Truncated:      true,
			OriginalLength: len(body),
		}
	}
	if !gjson.ValidBytes(body) {
		return ContentModerationAuditInput{}
	}

	accumulator := newContentModerationAuditAccumulator()
	// Query only fields used by the selected protocol. GetBytes copies a selected
	// value, so eagerly reading unrelated compatibility fields could otherwise
	// retain an attacker-controlled decoy as large as the whole request.
	switch protocol {
	case ContentModerationProtocolOpenAIChat, ContentModerationProtocolAnthropicMessages:
		messages := gjson.GetBytes(body, "messages")
		if messages.Exists() {
			collectMessagesCyberAuditInput(messages, accumulator)
		} else {
			collectResponsesCyberAuditInput(gjson.GetBytes(body, "input"), accumulator)
		}
	case ContentModerationProtocolOpenAIResponses:
		input := gjson.GetBytes(body, "input")
		switch {
		case input.Exists() && input.Type != gjson.Null:
			collectResponsesCyberAuditInput(input, accumulator)
		default:
			messages := gjson.GetBytes(body, "messages")
			if hasJSONArrayItems(messages) {
				collectMessagesCyberAuditInput(messages, accumulator)
				break
			}
			prompt := gjson.GetBytes(body, "prompt")
			if prompt.Type == gjson.String {
				accumulator.Append(prompt.String())
			} else if prompt.Exists() && prompt.Type != gjson.Null {
				collectCyberAuditOutputValue(prompt, accumulator)
			}
		}
	case ContentModerationProtocolOpenAIImages:
		prompt := gjson.GetBytes(body, "prompt")
		accumulator.Append(prompt.String())
	default:
		messages := gjson.GetBytes(body, "messages")
		if messages.Exists() && messages.Type != gjson.Null {
			collectMessagesCyberAuditInput(messages, accumulator)
			break
		}
		input := gjson.GetBytes(body, "input")
		if input.Exists() && input.Type != gjson.Null {
			collectResponsesCyberAuditInput(input, accumulator)
			break
		}
		prompt := gjson.GetBytes(body, "prompt")
		if prompt.Exists() && prompt.Type != gjson.Null {
			collectCyberAuditOutputValue(prompt, accumulator)
		} else {
			moderationInput := ExtractContentModerationInput("", body)
			accumulator.Append(moderationInput.RawText)
		}
	}

	result := accumulator.Result()
	result.ConversationJSON = buildCyberAuditConversation(protocol, body)
	return result
}

func collectResponsesCyberAuditInput(input gjson.Result, accumulator *contentModerationAuditAccumulator) {
	switch {
	case !input.Exists():
		return
	case input.Type == gjson.String:
		accumulator.Append(input.String())
		return
	case input.IsObject() || input.IsArray():
		collectResponsesCyberAuditItems(input, accumulator)
	}
}

func hasJSONArrayItems(value gjson.Result) bool {
	if !value.IsArray() {
		return false
	}
	found := false
	value.ForEach(func(_, _ gjson.Result) bool {
		found = true
		return false
	})
	return found
}

func forEachCyberAuditItem(value gjson.Result, visit func(index int, item gjson.Result)) {
	if value.IsObject() {
		visit(0, value)
		return
	}
	if !value.IsArray() {
		return
	}
	index := 0
	value.ForEach(func(_, item gjson.Result) bool {
		visit(index, item)
		index++
		return true
	})
}

func collectResponsesCyberAuditItems(items gjson.Result, accumulator *contentModerationAuditAccumulator) {
	latestUserIndex := -1
	forEachCyberAuditItem(items, func(i int, item gjson.Result) {
		if hasResponsesGenuineUserAuditText(item) {
			latestUserIndex = i
		}
	})

	forEachCyberAuditItem(items, func(i int, item gjson.Result) {
		if i == latestUserIndex {
			collectResponsesSelectedUserAuditText(item, accumulator)
		} else {
			collectResponsesSystemReminderAuditText(item, accumulator)
		}
		collectResponsesToolOutputAuditText(item, accumulator)
	})
}

func hasResponsesGenuineUserAuditText(item gjson.Result) bool {
	typ := strings.ToLower(strings.TrimSpace(item.Get("type").String()))
	if isResponsesToolOutputType(typ) {
		return false
	}
	role := strings.ToLower(strings.TrimSpace(item.Get("role").String()))
	if role != "user" && !(role == "" && typ == "input_text") {
		return false
	}
	if typ == "input_text" {
		return isGenuineCyberAuditText(item.Get("text").String())
	}
	if item.Get("content").Exists() {
		return hasGenuineCyberAuditPromptValue(item.Get("content"))
	}
	return item.Get("text").Exists() && isGenuineCyberAuditText(item.Get("text").String())
}

func collectResponsesSelectedUserAuditText(item gjson.Result, accumulator *contentModerationAuditAccumulator) {
	typ := strings.ToLower(strings.TrimSpace(item.Get("type").String()))
	if isResponsesToolOutputType(typ) {
		return
	}
	role := strings.ToLower(strings.TrimSpace(item.Get("role").String()))
	if role != "user" && !(role == "" && typ == "input_text") {
		return
	}
	if typ == "input_text" {
		accumulator.Append(item.Get("text").String())
		return
	}
	collectCyberAuditPromptValue(item.Get("content"), accumulator)
	if !item.Get("content").Exists() && item.Get("text").Exists() {
		accumulator.Append(item.Get("text").String())
	}
}

func collectResponsesToolOutputAuditText(item gjson.Result, accumulator *contentModerationAuditAccumulator) {
	typ := strings.ToLower(strings.TrimSpace(item.Get("type").String()))
	if !isResponsesToolOutputType(typ) {
		return
	}
	startParts := accumulator.partCount
	if item.Get("output").Exists() {
		collectCyberAuditOutputValue(item.Get("output"), accumulator)
	}
	if typ == "tool_search_output" && item.Get("tools").Exists() {
		collectCyberAuditOutputValue(item.Get("tools"), accumulator)
	}
	if item.Get("content").Exists() {
		collectCyberAuditOutputValue(item.Get("content"), accumulator)
	}
	if accumulator.partCount == startParts {
		collectCyberAuditOutputValue(item, accumulator)
	}
}

func isResponsesToolOutputType(typ string) bool {
	return typ == "tool_result" || typ == "function_result" || strings.HasSuffix(typ, "_output")
}

func collectMessagesCyberAuditInput(messages gjson.Result, accumulator *contentModerationAuditAccumulator) {
	if !messages.IsArray() {
		return
	}
	latestUserIndex := -1
	forEachCyberAuditItem(messages, func(i int, item gjson.Result) {
		if strings.ToLower(strings.TrimSpace(item.Get("role").String())) != "user" {
			return
		}
		if hasGenuineCyberAuditPromptValue(item.Get("content")) {
			latestUserIndex = i
		}
	})

	forEachCyberAuditItem(messages, func(i int, item gjson.Result) {
		role := strings.ToLower(strings.TrimSpace(item.Get("role").String()))
		switch role {
		case "tool", "function":
			collectCyberAuditOutputValue(item.Get("content"), accumulator)
		case "user":
			if i == latestUserIndex {
				collectCyberAuditPromptValue(item.Get("content"), accumulator)
			} else {
				collectCyberAuditSystemReminderValue(item.Get("content"), accumulator)
			}
			collectAnthropicToolResultAuditText(item.Get("content"), accumulator)
		}
	})
}

func hasGenuineCyberAuditPromptValue(value gjson.Result) bool {
	switch {
	case !value.Exists():
		return false
	case value.Type == gjson.String:
		return isGenuineCyberAuditText(value.String())
	case value.IsArray():
		found := false
		value.ForEach(func(_, item gjson.Result) bool {
			found = hasGenuineCyberAuditPromptValue(item)
			return !found
		})
		return found
	case value.IsObject():
		typ := strings.ToLower(strings.TrimSpace(value.Get("type").String()))
		if typ == "tool_result" || isResponsesToolOutputType(typ) {
			return false
		}
		if value.Get("text").Exists() {
			return isGenuineCyberAuditText(value.Get("text").String())
		}
		return value.Get("content").Exists() && hasGenuineCyberAuditPromptValue(value.Get("content"))
	default:
		return false
	}
}

func collectCyberAuditPromptValue(value gjson.Result, accumulator *contentModerationAuditAccumulator) {
	switch {
	case !value.Exists():
		return
	case value.Type == gjson.String:
		accumulator.Append(value.String())
	case value.IsArray():
		value.ForEach(func(_, item gjson.Result) bool {
			collectCyberAuditPromptValue(item, accumulator)
			return true
		})
	case value.IsObject():
		typ := strings.ToLower(strings.TrimSpace(value.Get("type").String()))
		if typ == "tool_result" || isResponsesToolOutputType(typ) {
			return
		}
		if value.Get("text").Exists() {
			accumulator.Append(value.Get("text").String())
			return
		}
		if value.Get("content").Exists() {
			collectCyberAuditPromptValue(value.Get("content"), accumulator)
		}
	}
}

func isGenuineCyberAuditText(text string) bool {
	trimmed := strings.TrimSpace(text)
	return trimmed != "" && !strings.HasPrefix(trimmed, "<system-reminder>")
}

func collectResponsesSystemReminderAuditText(item gjson.Result, accumulator *contentModerationAuditAccumulator) {
	typ := strings.ToLower(strings.TrimSpace(item.Get("type").String()))
	role := strings.ToLower(strings.TrimSpace(item.Get("role").String()))
	if isResponsesToolOutputType(typ) || (role != "user" && !(role == "" && typ == "input_text")) {
		return
	}
	if typ == "input_text" {
		appendCyberAuditSystemReminderText(accumulator, item.Get("text").String())
		return
	}
	collectCyberAuditSystemReminderValue(item.Get("content"), accumulator)
	if !item.Get("content").Exists() && item.Get("text").Exists() {
		appendCyberAuditSystemReminderText(accumulator, item.Get("text").String())
	}
}

func collectCyberAuditSystemReminderValue(value gjson.Result, accumulator *contentModerationAuditAccumulator) {
	switch {
	case !value.Exists():
		return
	case value.Type == gjson.String:
		appendCyberAuditSystemReminderText(accumulator, value.String())
	case value.IsArray():
		value.ForEach(func(_, item gjson.Result) bool {
			collectCyberAuditSystemReminderValue(item, accumulator)
			return true
		})
	case value.IsObject():
		typ := strings.ToLower(strings.TrimSpace(value.Get("type").String()))
		if typ == "tool_result" || isResponsesToolOutputType(typ) {
			return
		}
		if value.Get("text").Exists() {
			appendCyberAuditSystemReminderText(accumulator, value.Get("text").String())
			return
		}
		if value.Get("content").Exists() {
			collectCyberAuditSystemReminderValue(value.Get("content"), accumulator)
		}
	}
}

func appendCyberAuditSystemReminderText(accumulator *contentModerationAuditAccumulator, text string) {
	if strings.Contains(text, "<system-reminder>") {
		accumulator.Append(text)
	}
}

func collectAnthropicToolResultAuditText(value gjson.Result, accumulator *contentModerationAuditAccumulator) {
	if !value.Exists() {
		return
	}
	if value.IsArray() {
		value.ForEach(func(_, item gjson.Result) bool {
			collectAnthropicToolResultAuditText(item, accumulator)
			return true
		})
		return
	}
	if !value.IsObject() || strings.ToLower(strings.TrimSpace(value.Get("type").String())) != "tool_result" {
		return
	}
	if value.Get("content").Exists() {
		collectCyberAuditOutputValue(value.Get("content"), accumulator)
		return
	}
	collectCyberAuditOutputValue(value.Get("output"), accumulator)
}

func collectCyberAuditOutputValue(value gjson.Result, accumulator *contentModerationAuditAccumulator) {
	switch {
	case !value.Exists():
		return
	case value.Type == gjson.String:
		accumulator.Append(value.String())
	default:
		accumulator.Append(value.Raw)
	}
}

func truncateContentModerationAuditInput(text string) ContentModerationAuditInput {
	accumulator := newContentModerationAuditAccumulator()
	accumulator.appendString(text, false)
	return accumulator.Result()
}

func ExtractContentModerationText(protocol string, body []byte) string {
	return ExtractContentModerationInput(protocol, body).Text
}

// extractContentModerationKeywordText keeps user text and system-reminder
// blocks for local keyword checks, while excluding assistant/tool output.
func extractContentModerationKeywordText(protocol string, body []byte) string {
	if len(body) == 0 || !gjson.ValidBytes(body) {
		return ""
	}
	accumulator := newContentModerationAuditAccumulator()
	switch protocol {
	case ContentModerationProtocolOpenAIChat, ContentModerationProtocolAnthropicMessages:
		collectKeywordMessages(gjson.GetBytes(body, "messages"), accumulator)
	case ContentModerationProtocolOpenAIResponses:
		collectKeywordResponses(gjson.GetBytes(body, "input"), accumulator)
	case ContentModerationProtocolGemini:
		collectKeywordGemini(gjson.GetBytes(body, "contents"), accumulator)
	case ContentModerationProtocolOpenAIImages:
		collectCyberAuditPromptValue(gjson.GetBytes(body, "prompt"), accumulator)
	default:
		collectKeywordResponses(gjson.GetBytes(body, "input"), accumulator)
		collectKeywordMessages(gjson.GetBytes(body, "messages"), accumulator)
		collectKeywordGemini(gjson.GetBytes(body, "contents"), accumulator)
	}
	return accumulator.Result().Text
}

func collectKeywordMessages(messages gjson.Result, accumulator *contentModerationAuditAccumulator) {
	if !messages.IsArray() {
		return
	}
	items := messages.Array()
	if len(items) == 0 {
		return
	}
	last := items[len(items)-1]
	if !strings.EqualFold(strings.TrimSpace(last.Get("role").String()), "user") ||
		!hasKeywordUserContent(last.Get("content")) {
		return
	}
	latestUserIndex := -1
	forEachCyberAuditItem(messages, func(i int, item gjson.Result) {
		if strings.EqualFold(strings.TrimSpace(item.Get("role").String()), "user") &&
			hasKeywordUserContent(item.Get("content")) {
			latestUserIndex = i
		}
	})
	forEachCyberAuditItem(messages, func(i int, item gjson.Result) {
		if !strings.EqualFold(strings.TrimSpace(item.Get("role").String()), "user") {
			return
		}
		if i == latestUserIndex {
			collectCyberAuditPromptValue(item.Get("content"), accumulator)
			return
		}
		collectCyberAuditSystemReminderValue(item.Get("content"), accumulator)
	})
}

func collectKeywordResponses(input gjson.Result, accumulator *contentModerationAuditAccumulator) {
	if !input.Exists() {
		return
	}
	if input.Type == gjson.String {
		accumulator.Append(input.String())
		return
	}
	last, ok := lastResponsesTurnItem(input)
	if !ok || !hasResponsesKeywordUserAuditText(last) {
		return
	}
	latestUserIndex := -1
	forEachCyberAuditItem(input, func(i int, item gjson.Result) {
		if hasResponsesKeywordUserAuditText(item) {
			latestUserIndex = i
		}
	})
	forEachCyberAuditItem(input, func(i int, item gjson.Result) {
		if i == latestUserIndex {
			collectResponsesSelectedUserAuditText(item, accumulator)
			return
		}
		collectResponsesSystemReminderAuditText(item, accumulator)
	})
}

func collectKeywordGemini(contents gjson.Result, accumulator *contentModerationAuditAccumulator) {
	if !contents.IsArray() {
		return
	}
	items := contents.Array()
	if len(items) == 0 || !hasGeminiKeywordUserContent(items[len(items)-1]) {
		return
	}
	latestUserIndex := -1
	for i, item := range items {
		role := strings.ToLower(strings.TrimSpace(item.Get("role").String()))
		if role != "" && role != "user" {
			continue
		}
		parts := item.Get("parts")
		if !parts.IsArray() {
			continue
		}
		genuine := false
		parts.ForEach(func(_, part gjson.Result) bool {
			if part.Get("functionResponse").Exists() || part.Get("function_response").Exists() {
				return true
			}
			if isGenuineCyberAuditText(part.Get("text").String()) {
				genuine = true
			}
			return true
		})
		if genuine {
			latestUserIndex = i
		}
	}
	for i, item := range items {
		role := strings.ToLower(strings.TrimSpace(item.Get("role").String()))
		if role != "" && role != "user" {
			continue
		}
		item.Get("parts").ForEach(func(_, part gjson.Result) bool {
			if part.Get("functionResponse").Exists() || part.Get("function_response").Exists() {
				return true
			}
			text := part.Get("text").String()
			if i == latestUserIndex {
				accumulator.Append(text)
			} else if strings.Contains(text, "<system-reminder>") {
				accumulator.Append(text)
			}
			return true
		})
	}
}

func hasKeywordUserContent(value gjson.Result) bool {
	return hasGenuineCyberAuditPromptValue(value) || hasCyberAuditSystemReminderValue(value)
}

func hasCyberAuditSystemReminderValue(value gjson.Result) bool {
	accumulator := newContentModerationAuditAccumulator()
	collectCyberAuditSystemReminderValue(value, accumulator)
	return accumulator.partCount > 0
}

func hasResponsesKeywordUserAuditText(item gjson.Result) bool {
	typ := strings.ToLower(strings.TrimSpace(item.Get("type").String()))
	if isResponsesToolOutputType(typ) {
		return false
	}
	role := strings.ToLower(strings.TrimSpace(item.Get("role").String()))
	if role != "user" && !(role == "" && typ == "input_text") {
		return false
	}
	if typ == "input_text" {
		text := item.Get("text").String()
		return isGenuineCyberAuditText(text) || strings.Contains(text, "<system-reminder>")
	}
	if item.Get("content").Exists() {
		return hasKeywordUserContent(item.Get("content"))
	}
	text := item.Get("text").String()
	return item.Get("text").Exists() && (isGenuineCyberAuditText(text) || strings.Contains(text, "<system-reminder>"))
}

func hasGeminiKeywordUserContent(item gjson.Result) bool {
	role := strings.ToLower(strings.TrimSpace(item.Get("role").String()))
	if role != "" && role != "user" {
		return false
	}
	parts := item.Get("parts")
	if !parts.IsArray() {
		return false
	}
	found := false
	parts.ForEach(func(_, part gjson.Result) bool {
		if part.Get("functionResponse").Exists() || part.Get("function_response").Exists() {
			return true
		}
		text := part.Get("text").String()
		if isGenuineCyberAuditText(text) || strings.Contains(text, "<system-reminder>") {
			found = true
			return false
		}
		return true
	})
	return found
}

func ExtractContentModerationInput(protocol string, body []byte) ContentModerationInput {
	return extractContentModerationInput(protocol, body, true)
}

type moderationTextCollector struct {
	filterReminders bool
	keywordParts    *[]string
}

func extractContentModerationInput(protocol string, body []byte, filterReminders bool) ContentModerationInput {
	return extractContentModerationInputCore(protocol, body, filterReminders, true, nil)
}

// extractContentModerationInputFast 单次遍历请求体，同时产出语义审核输入（过滤 <system-reminder>）与本地关键词文本（保留 <system-reminder>）。
func extractContentModerationInputFast(protocol string, body []byte, includeKeywords, includeImages bool) (ContentModerationInput, string) {
	var kwParts []string
	var kwPtr *[]string
	if includeKeywords {
		kwPtr = &kwParts
	}
	content := extractContentModerationInputCore(protocol, body, true, includeImages, kwPtr)
	// Earlier user-supplied reminders are also in scope for local keyword checks.
	if includeKeywords && (bytes.Contains(body, []byte("<system-reminder>")) || bytes.Contains(body, []byte(`\u`)) || len(body) > maxModerationInputRunes) {
		if history := extractContentModerationKeywordText(protocol, body); history != "" {
			return content, history
		}
	}
	return content, normalizeContentModerationText(strings.Join(kwParts, "\n"))
}

func extractContentModerationInputCore(protocol string, body []byte, filterReminders, includeImages bool, keywordParts *[]string) ContentModerationInput {
	collector := moderationTextCollector{filterReminders: filterReminders, keywordParts: keywordParts}
	if len(body) == 0 || !gjson.ValidBytes(body) {
		return ContentModerationInput{}
	}
	var parts []string
	var images []string
	var imagesPtr *[]string
	if includeImages {
		imagesPtr = &images
	}
	switch protocol {
	case ContentModerationProtocolAnthropicMessages:
		collector.collectLastAnthropicUserMessage(gjson.GetBytes(body, "messages"), &parts, imagesPtr)
	case ContentModerationProtocolOpenAIChat:
		collector.collectLastRoleMessage(gjson.GetBytes(body, "messages"), "user", &parts, imagesPtr)
	case ContentModerationProtocolOpenAIResponses:
		collector.collectLastResponsesInput(gjson.GetBytes(body, "input"), &parts, imagesPtr)
	case ContentModerationProtocolGemini:
		collector.collectLastGeminiContent(gjson.GetBytes(body, "contents"), &parts, imagesPtr)
		collector.collectGeminiInteractionInput(gjson.GetBytes(body, "input"), &parts, imagesPtr)
		collector.addModerationText(&parts, gjson.GetBytes(body, "prompt").String())
	case ContentModerationProtocolOpenAIImages:
		collector.addModerationText(&parts, gjson.GetBytes(body, "prompt").String())
		collector.collectContentValue(gjson.GetBytes(body, "images"), &parts, imagesPtr)
	case ContentModerationProtocolTypeSafeSystemOne:
		// System One carries no client-harness reminder blocks, so a literal
		// <system-reminder> is ordinary user text and must never be skipped.
		moderationTextCollector{keywordParts: keywordParts}.collectSystemOneInput(body, &parts)
	default:
		collector.collectLastResponsesInput(gjson.GetBytes(body, "input"), &parts, imagesPtr)
		collector.collectLastRoleMessage(gjson.GetBytes(body, "messages"), "user", &parts, imagesPtr)
		collector.collectLastGeminiContent(gjson.GetBytes(body, "contents"), &parts, imagesPtr)
	}
	raw := strings.Join(parts, "\n")
	out := ContentModerationInput{RawText: raw, Text: raw, Images: images}
	if filterReminders {
		out.Normalize()
	} else {
		out.Text = normalizeContentModerationText(raw)
		out.Images = normalizeModerationImages(images)
	}
	return out
}

// collectSystemOneInput moderates every client-controlled text of a System One
// request: question IDs, every question field except the validated type,
// unknown top-level extension fields, and the evaluated state. Object keys are
// sent to Jev as part of the JSON, so they are moderated like values.
func (collector moderationTextCollector) collectSystemOneInput(body []byte, parts *[]string) {
	root := gjson.ParseBytes(body)
	questions := root.Get("questions")
	if !questions.IsObject() {
		collector.collectSystemOneText(questions, parts)
	}
	questions.ForEach(func(id, question gjson.Result) bool {
		collector.addModerationText(parts, id.String())
		if !question.IsObject() {
			collector.collectSystemOneText(question, parts)
			return true
		}
		question.ForEach(func(field, value gjson.Result) bool {
			switch field.String() {
			case "type":
				return true
			case "instructions", "criteria":
			default:
				collector.addModerationText(parts, field.String())
			}
			collector.collectSystemOneText(value, parts)
			return true
		})
		return true
	})
	root.ForEach(func(field, value gjson.Result) bool {
		switch field.String() {
		case "model", "stream", "state", "questions":
			return true
		}
		collector.addModerationText(parts, field.String())
		collector.collectSystemOneText(value, parts)
		return true
	})
	collector.collectSystemOneText(root.Get("state"), parts)
}

func (collector moderationTextCollector) collectSystemOneText(value gjson.Result, parts *[]string) {
	switch {
	case !value.Exists():
		return
	case value.Type == gjson.String:
		collector.addModerationText(parts, value.String())
	case value.IsArray():
		value.ForEach(func(_, child gjson.Result) bool {
			collector.collectSystemOneText(child, parts)
			return true
		})
	case value.IsObject():
		value.ForEach(func(key, child gjson.Result) bool {
			collector.addModerationText(parts, key.String())
			collector.collectSystemOneText(child, parts)
			return true
		})
	}
}

func lastJSONArrayElement(arr gjson.Result) (gjson.Result, bool) {
	var last gjson.Result
	var found bool
	arr.ForEach(func(_, item gjson.Result) bool {
		last = item
		found = true
		return true
	})
	return last, found
}

func (collector moderationTextCollector) collectLastRoleMessage(messages gjson.Result, role string, parts *[]string, images *[]string) {
	if !messages.IsArray() {
		return
	}
	last, ok := lastJSONArrayElement(messages)
	if !ok {
		return
	}
	if strings.ToLower(strings.TrimSpace(last.Get("role").String())) != role {
		return
	}
	var candidate []string
	var candidateKeywords []string
	var candidateImages []string
	sub := moderationTextCollector{filterReminders: collector.filterReminders}
	if collector.keywordParts != nil {
		sub.keywordParts = &candidateKeywords
	}
	var candidateImagesPtr *[]string
	if images != nil {
		candidateImagesPtr = &candidateImages
	}
	sub.collectContentValue(last.Get("content"), &candidate, candidateImagesPtr)
	hasText := normalizeContentModerationText(strings.Join(candidate, "\n")) != "" ||
		(len(candidateKeywords) > 0 && normalizeContentModerationText(strings.Join(candidateKeywords, "\n")) != "")
	if !hasText && len(candidateImages) == 0 {
		return
	}
	*parts = append(*parts, candidate...)
	if collector.keywordParts != nil && len(candidateKeywords) > 0 {
		*collector.keywordParts = append(*collector.keywordParts, candidateKeywords...)
	}
	if images != nil {
		*images = append(*images, candidateImages...)
	}
}

func (collector moderationTextCollector) collectLastAnthropicUserMessage(messages gjson.Result, parts *[]string, images *[]string) {
	if !messages.IsArray() {
		return
	}
	// Anthropic requests may append a system message after the user turn. It
	// does not represent a new model/tool turn, so retain the latest user
	// content while continuing to reject assistant/tool-ended loops.
	var lastNonSystem gjson.Result
	var lastRole string
	var found bool
	messages.ForEach(func(_, item gjson.Result) bool {
		r := strings.ToLower(strings.TrimSpace(item.Get("role").String()))
		if r == "system" {
			return true
		}
		lastNonSystem = item
		lastRole = r
		found = true
		return true
	})
	if !found || lastRole != "user" {
		return
	}
	var candidate []string
	var candidateKeywords []string
	var candidateImages []string
	sub := moderationTextCollector{filterReminders: collector.filterReminders}
	if collector.keywordParts != nil {
		sub.keywordParts = &candidateKeywords
	}
	var candidateImagesPtr *[]string
	if images != nil {
		candidateImagesPtr = &candidateImages
	}
	sub.collectAnthropicUserContentValue(lastNonSystem.Get("content"), &candidate, candidateImagesPtr)
	hasText := normalizeContentModerationText(strings.Join(candidate, "\n")) != "" ||
		(len(candidateKeywords) > 0 && normalizeContentModerationText(strings.Join(candidateKeywords, "\n")) != "")
	if !hasText && len(candidateImages) == 0 {
		return
	}
	*parts = append(*parts, candidate...)
	if collector.keywordParts != nil && len(candidateKeywords) > 0 {
		*collector.keywordParts = append(*collector.keywordParts, candidateKeywords...)
	}
	if images != nil {
		*images = append(*images, candidateImages...)
	}
}

func (collector moderationTextCollector) collectAnthropicUserContentValue(value gjson.Result, parts *[]string, images *[]string) {
	switch {
	case !value.Exists():
		return
	case value.Type == gjson.String:
		raw := value.String()
		if !collector.filterReminders || !isAnthropicSystemReminderText(raw) {
			collector.addModerationText(parts, raw)
		} else if collector.keywordParts != nil {
			collector.addKeywordOnlyText(raw)
		}
	case value.IsArray():
		value.ForEach(func(_, item gjson.Result) bool {
			collector.collectAnthropicUserContentValue(item, parts, images)
			return true
		})
	case value.IsObject():
		typ := strings.ToLower(strings.TrimSpace(value.Get("type").String()))
		switch typ {
		case "", "text", "input_text", "message":
			if value.Get("text").Exists() {
				raw := value.Get("text").String()
				if !collector.filterReminders || !isAnthropicSystemReminderText(raw) {
					collector.addModerationText(parts, raw)
				} else if collector.keywordParts != nil {
					collector.addKeywordOnlyText(raw)
				}
			}
			if value.Get("content").Exists() {
				collector.collectAnthropicUserContentValue(value.Get("content"), parts, images)
			}
		case "image_url", "input_image", "image":
			collector.collectContentValue(value, parts, images)
		}
	}
}

func isAnthropicSystemReminderText(text string) bool {
	return strings.HasPrefix(strings.TrimSpace(text), "<system-reminder>")
}

func (collector moderationTextCollector) collectLastResponsesInput(input gjson.Result, parts *[]string, images *[]string) {
	switch {
	case !input.Exists():
		return
	case input.Type == gjson.String:
		collector.addModerationText(parts, input.String())
	case input.IsArray():
		last, ok := lastResponsesTurnItem(input)
		if !ok {
			return
		}
		collector.collectSingleResponsesItem(last, parts, images)
	case input.IsObject():
		collector.collectSingleResponsesItem(input, parts, images)
	}
}

// lastResponsesTurnItem returns the last input item that belongs to the
// conversation turn. Codex appends a configuration_update item after the user
// message, and clients may append system/developer messages; neither starts a
// new model/tool turn, so they must not hide the latest user input. Requests
// that end with assistant output or tool items are still returned as-is.
func lastResponsesTurnItem(input gjson.Result) (gjson.Result, bool) {
	if input.IsObject() {
		return input, !isResponsesNonTurnItem(input)
	}
	if !input.IsArray() {
		return gjson.Result{}, false
	}
	var last gjson.Result
	var found bool
	input.ForEach(func(_, item gjson.Result) bool {
		if isResponsesNonTurnItem(item) {
			return true
		}
		last = item
		found = true
		return true
	})
	return last, found
}

func isResponsesNonTurnItem(item gjson.Result) bool {
	if strings.ToLower(strings.TrimSpace(item.Get("type").String())) == "configuration_update" {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(item.Get("role").String())) {
	case "system", "developer":
		return true
	}
	return false
}

func (collector moderationTextCollector) collectSingleResponsesItem(item gjson.Result, parts *[]string, images *[]string) {
	role := strings.ToLower(strings.TrimSpace(item.Get("role").String()))
	if role != "" && role != "user" {
		return
	}
	var candidate []string
	var candidateKeywords []string
	var candidateImages []string
	sub := moderationTextCollector{filterReminders: collector.filterReminders}
	if collector.keywordParts != nil {
		sub.keywordParts = &candidateKeywords
	}
	var candidateImagesPtr *[]string
	if images != nil {
		candidateImagesPtr = &candidateImages
	}
	sub.collectContentValue(item.Get("content"), &candidate, candidateImagesPtr)
	if item.Get("type").String() == "input_text" || item.Get("text").Exists() {
		sub.collectContentValue(item, &candidate, candidateImagesPtr)
	}
	hasRawText := normalizeContentModerationText(strings.Join(candidate, "\n")) != "" ||
		(len(candidateKeywords) > 0 && normalizeContentModerationText(strings.Join(candidateKeywords, "\n")) != "")
	if !hasRawText && len(candidateImages) == 0 {
		if collector.filterReminders && collector.keywordParts == nil {
			rawCheck := moderationTextCollector{}
			var rawParts []string
			rawCheck.collectContentValue(item.Get("content"), &rawParts, nil)
			if item.Get("type").String() == "input_text" || item.Get("text").Exists() {
				rawCheck.collectContentValue(item, &rawParts, nil)
			}
			hasRawText = normalizeContentModerationText(strings.Join(rawParts, "\n")) != ""
		}
		if !hasRawText {
			return
		}
	}
	*parts = append(*parts, candidate...)
	if collector.keywordParts != nil && len(candidateKeywords) > 0 {
		*collector.keywordParts = append(*collector.keywordParts, candidateKeywords...)
	}
	if images != nil && len(candidateImages) > 0 {
		*images = append(*images, candidateImages...)
	}
}

func (collector moderationTextCollector) collectLastGeminiContent(contents gjson.Result, parts *[]string, images *[]string) {
	if !contents.IsArray() {
		return
	}
	last, ok := lastJSONArrayElement(contents)
	if !ok {
		return
	}
	role := strings.ToLower(strings.TrimSpace(last.Get("role").String()))
	if role != "" && role != "user" {
		return
	}
	var candidate []string
	var candidateKeywords []string
	var candidateImages []string
	sub := moderationTextCollector{filterReminders: collector.filterReminders}
	if collector.keywordParts != nil {
		sub.keywordParts = &candidateKeywords
	}
	var candidateImagesPtr *[]string
	if images != nil {
		candidateImagesPtr = &candidateImages
	}
	if arr := last.Get("parts"); arr.IsArray() {
		arr.ForEach(func(_, part gjson.Result) bool {
			sub.addModerationText(&candidate, part.Get("text").String())
			if candidateImagesPtr != nil {
				addGeminiModerationImage(candidateImagesPtr, part)
			}
			return true
		})
	}
	hasText := normalizeContentModerationText(strings.Join(candidate, "\n")) != "" ||
		(len(candidateKeywords) > 0 && normalizeContentModerationText(strings.Join(candidateKeywords, "\n")) != "")
	if !hasText && len(candidateImages) == 0 {
		return
	}
	*parts = append(*parts, candidate...)
	if collector.keywordParts != nil && len(candidateKeywords) > 0 {
		*collector.keywordParts = append(*collector.keywordParts, candidateKeywords...)
	}
	if images != nil {
		*images = append(*images, candidateImages...)
	}
}

func (collector moderationTextCollector) collectGeminiInteractionInput(input gjson.Result, parts *[]string, images *[]string) {
	switch {
	case !input.Exists():
		return
	case input.Type == gjson.String:
		collector.addModerationText(parts, input.String())
	case input.IsObject():
		role := strings.ToLower(strings.TrimSpace(input.Get("role").String()))
		if role != "" && role != "user" {
			return
		}
		if input.Get("parts").IsArray() {
			collector.collectGeminiInteractionParts(input.Get("parts"), parts, images)
			return
		}
		collector.collectContentValue(input, parts, images)
	case input.IsArray():
		hasRoleTurn := false
		input.ForEach(func(_, item gjson.Result) bool {
			if item.IsObject() && strings.TrimSpace(item.Get("role").String()) != "" {
				hasRoleTurn = true
				return false
			}
			return true
		})
		if hasRoleTurn {
			last, ok := lastJSONArrayElement(input)
			if !ok {
				return
			}
			role := strings.ToLower(strings.TrimSpace(last.Get("role").String()))
			if role != "" && role != "user" {
				return
			}
			if last.Get("parts").IsArray() {
				collector.collectGeminiInteractionParts(last.Get("parts"), parts, images)
				return
			}
			collector.collectContentValue(last.Get("content"), parts, images)
			if last.Get("text").Exists() {
				collector.addModerationText(parts, last.Get("text").String())
			}
			return
		}
		input.ForEach(func(_, item gjson.Result) bool {
			if item.IsObject() && (item.Get("inline_data").IsObject() || item.Get("inlineData").IsObject() || item.Get("file_data").IsObject() || item.Get("fileData").IsObject()) {
				collector.addModerationText(parts, item.Get("text").String())
				if images != nil {
					addGeminiModerationImage(images, item)
				}
				return true
			}
			collector.collectContentValue(item, parts, images)
			return true
		})
	}
}

func (collector moderationTextCollector) collectGeminiInteractionParts(arr gjson.Result, parts *[]string, images *[]string) {
	arr.ForEach(func(_, part gjson.Result) bool {
		collector.addModerationText(parts, part.Get("text").String())
		if images != nil {
			addGeminiModerationImage(images, part)
		}
		return true
	})
}

func (collector moderationTextCollector) collectContentValue(value gjson.Result, parts *[]string, images *[]string) {
	switch {
	case !value.Exists():
		return
	case value.Type == gjson.String:
		collector.addModerationText(parts, value.String())
	case value.IsArray():
		value.ForEach(func(_, item gjson.Result) bool {
			collector.collectContentValue(item, parts, images)
			return true
		})
	case value.IsObject():
		typ := strings.ToLower(strings.TrimSpace(value.Get("type").String()))
		if images != nil {
			addModerationImage(images, value.Get("image_url.url").String())
			addModerationImage(images, value.Get("image_url").String())
			addModerationImage(images, value.Get("url").String())
			addModerationImage(images, value.Get("uri").String())
			addModerationImage(images, value.Get("file_uri").String())
			addModerationImage(images, value.Get("fileUri").String())
			// Anthropic URL image sources ({"type":"url","url":...}) are forwarded
			// upstream as-is, so they must be moderated like any other image URL.
			addModerationImage(images, value.Get("source.url").String())
			addModerationImageData(images, value.Get("source.media_type").String(), value.Get("source.data").String())
			addModerationImageData(images, value.Get("source.mediaType").String(), value.Get("source.data").String())
			addModerationImageData(images, value.Get("media_type").String(), value.Get("data").String())
			addModerationImageData(images, value.Get("mime_type").String(), value.Get("data").String())
			addModerationImageData(images, value.Get("mimeType").String(), value.Get("data").String())
			addModerationImage(images, value.Get("source.data").String())
			addModerationImage(images, value.Get("data").String())
			addModerationImage(images, value.Get("base64").String())
		}
		switch typ {
		case "", "text", "input_text", "message":
			if value.Get("text").Exists() {
				collector.addModerationText(parts, value.Get("text").String())
			}
			if value.Get("content").Exists() {
				collector.collectContentValue(value.Get("content"), parts, images)
			}
		case "image_url", "input_image", "image":
		}
	}
}

func addGeminiModerationImage(images *[]string, part gjson.Result) {
	if inlineData := part.Get("inline_data"); inlineData.IsObject() {
		mimeType := strings.TrimSpace(inlineData.Get("mime_type").String())
		data := strings.TrimSpace(inlineData.Get("data").String())
		if mimeType != "" && data != "" {
			addModerationImage(images, fmt.Sprintf("data:%s;base64,%s", mimeType, data))
		}
	}
	if inlineData := part.Get("inlineData"); inlineData.IsObject() {
		mimeType := strings.TrimSpace(inlineData.Get("mimeType").String())
		data := strings.TrimSpace(inlineData.Get("data").String())
		if mimeType != "" && data != "" {
			addModerationImage(images, fmt.Sprintf("data:%s;base64,%s", mimeType, data))
		}
	}
	addModerationImage(images, part.Get("file_data.file_uri").String())
	addModerationImage(images, part.Get("fileData.fileUri").String())
}

func addModerationImageData(images *[]string, mimeType string, data string) {
	mimeType = strings.TrimSpace(mimeType)
	data = strings.TrimSpace(data)
	if mimeType == "" || data == "" {
		return
	}
	addModerationImage(images, fmt.Sprintf("data:%s;base64,%s", mimeType, data))
}

func addModerationImage(images *[]string, image string) {
	image = strings.TrimSpace(image)
	if image == "" {
		return
	}
	if strings.HasPrefix(image, "data:") || strings.HasPrefix(image, "http://") || strings.HasPrefix(image, "https://") {
		*images = append(*images, image)
	}
}

func normalizeModerationImages(images []string) []string {
	out := make([]string, 0, len(images))
	seen := make(map[string]struct{}, len(images))
	for _, image := range images {
		image = strings.TrimSpace(image)
		if image == "" {
			continue
		}
		if _, ok := seen[image]; ok {
			continue
		}
		seen[image] = struct{}{}
		out = append(out, image)
	}
	return out
}

func limitContentModerationImages(images []string) []string {
	if len(images) <= maxContentModerationInputImages {
		return images
	}
	idx, err := rand.Int(rand.Reader, big.NewInt(int64(len(images))))
	if err != nil {
		return images[:maxContentModerationInputImages]
	}
	return []string{images[int(idx.Int64())]}
}

func (collector moderationTextCollector) addKeywordOnlyText(text string) {
	if collector.keywordParts == nil {
		return
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	*collector.keywordParts = append(*collector.keywordParts, text)
}

func (collector moderationTextCollector) addModerationText(parts *[]string, text string) {
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	if collector.keywordParts != nil {
		*collector.keywordParts = append(*collector.keywordParts, text)
	}
	if collector.filterReminders && strings.Contains(text, "<system-reminder>") {
		return
	}
	*parts = append(*parts, text)
}

func normalizeContentModerationText(text string) string {
	return strings.Join(strings.Fields(strings.TrimSpace(text)), " ")
}

// InferContentModerationProtocol maps an inbound gateway endpoint (and optional
// request body fallback) to the corresponding content moderation protocol.
func InferContentModerationProtocol(inboundEndpoint string, body []byte) string {
	ep := strings.ToLower(strings.TrimSpace(inboundEndpoint))
	switch {
	case strings.Contains(ep, "/messages"):
		return ContentModerationProtocolAnthropicMessages
	case strings.Contains(ep, "/chat/completions"):
		return ContentModerationProtocolOpenAIChat
	case strings.Contains(ep, "/images"):
		return ContentModerationProtocolOpenAIImages
	case strings.Contains(ep, "/responses"):
		return ContentModerationProtocolOpenAIResponses
	case strings.Contains(ep, ":generatecontent"), strings.Contains(ep, ":streamgeneratecontent"):
		return ContentModerationProtocolGemini
	}
	root := openAIRequestPayloadView(body)
	if root.Exists() && root.IsObject() {
		if root.Get("input").Exists() {
			return ContentModerationProtocolOpenAIResponses
		}
		if root.Get("messages").Exists() {
			if root.Get("system").Exists() || root.Get("metadata.user_id").Exists() {
				return ContentModerationProtocolAnthropicMessages
			}
			return ContentModerationProtocolOpenAIChat
		}
		if root.Get("contents").Exists() {
			return ContentModerationProtocolGemini
		}
		if root.Get("prompt").Exists() {
			return ContentModerationProtocolOpenAIImages
		}
	}
	return ContentModerationProtocolOpenAIResponses
}

// ExtractPostModerationAuditText extracts human-readable audit evidence from a
// request body AFTER an upstream safety/cyber/safeguard hit.
//
// Unlike pre-request ExtractContentModerationText (which intentionally inspects
// only the final item when it is a direct user message to avoid re-moderating
// every tool-loop turn), post-upstream audit walks backwards to recover the
// latest user prompt even when the blocked turn ended on a tool output, and
// attaches a concise trailing [Tool Output] excerpt when present. It also
// unwraps Responses WebSocket response.create envelopes.
func ExtractPostModerationAuditText(protocol string, body []byte) string {
	if len(body) == 0 {
		return ""
	}
	root := openAIRequestPayloadView(body)
	if !root.Exists() || !root.IsObject() {
		return ""
	}
	if strings.TrimSpace(protocol) == "" {
		protocol = InferContentModerationProtocol("", body)
	}

	var latestUserText string
	var trailingToolText string

	switch protocol {
	case ContentModerationProtocolAnthropicMessages:
		latestUserText, trailingToolText = extractPostAuditAnthropicMessages(root.Get("messages"))
	case ContentModerationProtocolOpenAIChat:
		latestUserText, trailingToolText = extractPostAuditOpenAIChat(root.Get("messages"))
	case ContentModerationProtocolOpenAIResponses:
		latestUserText, trailingToolText = extractPostAuditOpenAIResponses(root.Get("input"))
		if latestUserText == "" && trailingToolText == "" && root.Get("messages").Exists() {
			latestUserText, trailingToolText = extractPostAuditOpenAIChat(root.Get("messages"))
		}
	case ContentModerationProtocolOpenAIImages:
		latestUserText = cleanPostAuditMultilineText(root.Get("prompt").String())
	case ContentModerationProtocolGemini:
		latestUserText = extractPostAuditGemini(root.Get("contents"))
	default:
		latestUserText, trailingToolText = extractPostAuditOpenAIResponses(root.Get("input"))
		if latestUserText == "" && trailingToolText == "" {
			latestUserText, trailingToolText = extractPostAuditOpenAIChat(root.Get("messages"))
		}
		if latestUserText == "" && trailingToolText == "" {
			latestUserText = extractPostAuditGemini(root.Get("contents"))
		}
	}

	latestUserText = cleanPostAuditMultilineText(latestUserText)
	trailingToolText = cleanPostAuditMultilineText(trailingToolText)

	switch {
	case latestUserText != "" && trailingToolText != "":
		const userBudget = 2600
		const toolBudget = 1200
		return trimRunes(latestUserText, userBudget) + "\n\n[Tool Output]\n" + trimRunes(trailingToolText, toolBudget)
	case latestUserText != "":
		return latestUserText
	case trailingToolText != "":
		return "[Tool Output]\n" + trailingToolText
	default:
		return ""
	}
}

func extractPostAuditAnthropicMessages(messages gjson.Result) (string, string) {
	if !messages.IsArray() {
		return "", ""
	}
	arr := messages.Array()
	var latestUser, trailingTool string
	for i := len(arr) - 1; i >= 0; i-- {
		msg := arr[i]
		role := strings.ToLower(strings.TrimSpace(msg.Get("role").String()))
		if role != "user" {
			continue
		}
		content := msg.Get("content")
		var userParts []string
		var rawUserParts []string
		var toolParts []string
		collectPostAuditAnthropicContent(content, &userParts, &rawUserParts, &toolParts)

		if trailingTool == "" && latestUser == "" && len(toolParts) > 0 {
			trailingTool = strings.Join(toolParts, "\n")
		}
		userText := cleanPostAuditMultilineText(strings.Join(userParts, "\n"))
		if userText == "" && len(toolParts) == 0 {
			userText = cleanPostAuditMultilineText(strings.Join(rawUserParts, "\n"))
		}
		if userText != "" {
			latestUser = userText
			break
		}
	}
	return latestUser, trailingTool
}

func collectPostAuditAnthropicContent(value gjson.Result, userParts, rawUserParts, toolParts *[]string) {
	switch {
	case !value.Exists():
		return
	case value.Type == gjson.String:
		raw := strings.TrimSpace(value.String())
		if raw == "" {
			return
		}
		*rawUserParts = append(*rawUserParts, raw)
		if !isAnthropicSystemReminderText(raw) && !strings.Contains(raw, "<system-reminder>") {
			*userParts = append(*userParts, raw)
		}
	case value.IsArray():
		value.ForEach(func(_, item gjson.Result) bool {
			collectPostAuditAnthropicContent(item, userParts, rawUserParts, toolParts)
			return true
		})
	case value.IsObject():
		typ := strings.ToLower(strings.TrimSpace(value.Get("type").String()))
		switch typ {
		case "tool_result":
			collectPostAuditFlexibleText(value.Get("content"), toolParts, false)
		case "", "text", "input_text", "message":
			if value.Get("text").Exists() {
				raw := strings.TrimSpace(value.Get("text").String())
				if raw != "" {
					*rawUserParts = append(*rawUserParts, raw)
					if !isAnthropicSystemReminderText(raw) && !strings.Contains(raw, "<system-reminder>") {
						*userParts = append(*userParts, raw)
					}
				}
			}
			if value.Get("content").Exists() {
				collectPostAuditAnthropicContent(value.Get("content"), userParts, rawUserParts, toolParts)
			}
		}
	}
}

func extractPostAuditOpenAIChat(messages gjson.Result) (string, string) {
	if !messages.IsArray() {
		return "", ""
	}
	arr := messages.Array()
	var latestUser, trailingTool string
	for i := len(arr) - 1; i >= 0; i-- {
		msg := arr[i]
		role := strings.ToLower(strings.TrimSpace(msg.Get("role").String()))
		switch role {
		case "tool", "function":
			if trailingTool == "" && latestUser == "" {
				var toolParts []string
				collectPostAuditFlexibleText(msg.Get("content"), &toolParts, false)
				trailingTool = cleanPostAuditMultilineText(strings.Join(toolParts, "\n"))
			}
		case "user":
			var filteredParts, rawParts []string
			collectPostAuditFlexibleText(msg.Get("content"), &filteredParts, true)
			userText := cleanPostAuditMultilineText(strings.Join(filteredParts, "\n"))
			if userText == "" {
				collectPostAuditFlexibleText(msg.Get("content"), &rawParts, false)
				userText = cleanPostAuditMultilineText(strings.Join(rawParts, "\n"))
			}
			if userText != "" {
				latestUser = userText
				return latestUser, trailingTool
			}
		}
	}
	return latestUser, trailingTool
}

func extractPostAuditOpenAIResponses(input gjson.Result) (string, string) {
	switch {
	case !input.Exists():
		return "", ""
	case input.Type == gjson.String:
		return cleanPostAuditMultilineText(input.String()), ""
	case input.IsObject():
		return extractPostAuditSingleResponsesItem(input)
	case input.IsArray():
		arr := input.Array()
		var latestUser, trailingTool string
		for i := len(arr) - 1; i >= 0; i-- {
			userText, toolText := extractPostAuditSingleResponsesItem(arr[i])
			if trailingTool == "" && latestUser == "" && toolText != "" {
				trailingTool = toolText
			}
			if userText != "" {
				latestUser = userText
				break
			}
		}
		return latestUser, trailingTool
	default:
		return "", ""
	}
}

func extractPostAuditSingleResponsesItem(item gjson.Result) (string, string) {
	if item.Type == gjson.String {
		return cleanPostAuditMultilineText(item.String()), ""
	}
	if !item.IsObject() {
		return "", ""
	}
	typ := strings.ToLower(strings.TrimSpace(item.Get("type").String()))
	role := strings.ToLower(strings.TrimSpace(item.Get("role").String()))

	switch typ {
	case "function_call_output", "custom_tool_call_output", "computer_call_output":
		var toolParts []string
		collectPostAuditFlexibleText(item.Get("output"), &toolParts, false)
		return "", cleanPostAuditMultilineText(strings.Join(toolParts, "\n"))
	case "function_call", "tool_call", "custom_tool_call", "computer_call", "reasoning", "output_text", "item_reference":
		return "", ""
	}
	if role == "tool" || role == "function" {
		var toolParts []string
		collectPostAuditFlexibleText(item.Get("content"), &toolParts, false)
		if len(toolParts) == 0 {
			collectPostAuditFlexibleText(item.Get("output"), &toolParts, false)
		}
		return "", cleanPostAuditMultilineText(strings.Join(toolParts, "\n"))
	}
	if role != "" && role != "user" {
		return "", ""
	}

	var filteredParts, rawParts []string
	collectPostAuditFlexibleText(item.Get("content"), &filteredParts, true)
	if typ == "input_text" || item.Get("text").Exists() {
		collectPostAuditFlexibleText(item.Get("text"), &filteredParts, true)
	}
	userText := cleanPostAuditMultilineText(strings.Join(filteredParts, "\n"))
	if userText == "" {
		collectPostAuditFlexibleText(item.Get("content"), &rawParts, false)
		if typ == "input_text" || item.Get("text").Exists() {
			collectPostAuditFlexibleText(item.Get("text"), &rawParts, false)
		}
		userText = cleanPostAuditMultilineText(strings.Join(rawParts, "\n"))
	}
	return userText, ""
}

func extractPostAuditGemini(contents gjson.Result) string {
	if !contents.IsArray() {
		return ""
	}
	arr := contents.Array()
	for i := len(arr) - 1; i >= 0; i-- {
		item := arr[i]
		role := strings.ToLower(strings.TrimSpace(item.Get("role").String()))
		if role != "" && role != "user" {
			continue
		}
		var parts []string
		if p := item.Get("parts"); p.IsArray() {
			p.ForEach(func(_, part gjson.Result) bool {
				if t := strings.TrimSpace(part.Get("text").String()); t != "" {
					parts = append(parts, t)
				}
				return true
			})
		}
		if text := cleanPostAuditMultilineText(strings.Join(parts, "\n")); text != "" {
			return text
		}
	}
	return ""
}

func collectPostAuditFlexibleText(value gjson.Result, parts *[]string, filterReminders bool) {
	switch {
	case !value.Exists():
		return
	case value.Type == gjson.String:
		raw := strings.TrimSpace(value.String())
		if raw == "" {
			return
		}
		if filterReminders && strings.Contains(raw, "<system-reminder>") {
			return
		}
		*parts = append(*parts, raw)
	case value.IsArray():
		value.ForEach(func(_, item gjson.Result) bool {
			collectPostAuditFlexibleText(item, parts, filterReminders)
			return true
		})
	case value.IsObject():
		typ := strings.ToLower(strings.TrimSpace(value.Get("type").String()))
		switch typ {
		case "image_url", "input_image", "image":
			return
		case "tool_result":
			collectPostAuditFlexibleText(value.Get("content"), parts, filterReminders)
		default:
			if value.Get("text").Exists() {
				collectPostAuditFlexibleText(value.Get("text"), parts, filterReminders)
			}
			if value.Get("content").Exists() {
				collectPostAuditFlexibleText(value.Get("content"), parts, filterReminders)
			}
			if value.Get("output").Exists() {
				collectPostAuditFlexibleText(value.Get("output"), parts, filterReminders)
			}
		}
	}
}

func cleanPostAuditMultilineText(text string) string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	lines := strings.Split(text, "\n")
	out := make([]string, 0, len(lines))
	emptyRun := 0
	for _, line := range lines {
		trimmedRight := strings.TrimRight(line, " \t")
		if strings.TrimSpace(trimmedRight) == "" {
			emptyRun++
			if emptyRun <= 1 && len(out) > 0 {
				out = append(out, "")
			}
			continue
		}
		emptyRun = 0
		out = append(out, trimmedRight)
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}
