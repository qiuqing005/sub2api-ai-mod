package service

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/require"
)

func parseAuditConversation(t *testing.T, value string) auditConversation {
	t.Helper()
	var snapshot auditConversation
	require.NoError(t, json.Unmarshal([]byte(value), &snapshot))
	require.Equal(t, 1, snapshot.Version)
	return snapshot
}

func TestCyberAuditConversationChatPreservesRolesAndTools(t *testing.T) {
	body := []byte(`{"messages":[
		{"role":"system","content":"rules"},
		{"role":"user","content":"inspect artifact"},
		{"role":"assistant","content":"checking","tool_calls":[{"id":"call_1","type":"function","function":{"name":"inspect","arguments":"{\"path\":\"local.txt\"}"}}]},
		{"role":"tool","tool_call_id":"call_1","content":"tool output"},
		{"role":"assistant","content":"summary"},
		{"role":"user","content":"follow up"}]}`)
	snapshot := parseAuditConversation(t, buildCyberAuditConversation(ContentModerationProtocolOpenAIChat, body))
	require.False(t, snapshot.Truncated)
	require.Len(t, snapshot.Messages, 7)
	require.Equal(t, "system", snapshot.Messages[0].Role)
	require.Equal(t, "checking", snapshot.Messages[2].Text)
	require.Equal(t, "tool_call", snapshot.Messages[3].Type)
	require.Equal(t, "inspect", snapshot.Messages[3].Name)
	require.Equal(t, "call_1", snapshot.Messages[4].CallID)
	require.Equal(t, "tool", snapshot.Messages[4].Role)
	require.Equal(t, "summary", snapshot.Messages[5].Text)
	require.Equal(t, "follow up", snapshot.Messages[6].Text)
}

func TestCyberAuditConversationResponsesAndAnthropic(t *testing.T) {
	for _, tt := range []struct{ name, protocol, body string }{
		{"responses", ContentModerationProtocolOpenAIResponses, `{"instructions":"rules","input":[
			{"role":"user","content":[{"type":"input_text","text":"question"}]},
			{"type":"function_call","call_id":"c1","name":"inspect","arguments":"{}"},
			{"type":"function_call_output","call_id":"c1","output":"result"},
			{"role":"assistant","content":[{"type":"output_text","text":"answer"}]}]}`},
		{"anthropic", ContentModerationProtocolAnthropicMessages, `{"system":"rules","messages":[
			{"role":"user","content":[{"type":"text","text":"question"}]},
			{"role":"assistant","content":[{"type":"tool_use","id":"c1","name":"inspect","input":{}}]},
			{"role":"user","content":[{"type":"tool_result","tool_use_id":"c1","content":"result"}]},
			{"role":"assistant","content":[{"type":"text","text":"answer"}]}]}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			snapshot := parseAuditConversation(t, buildCyberAuditConversation(tt.protocol, []byte(tt.body)))
			require.Len(t, snapshot.Messages, 5)
			require.Equal(t, "rules", snapshot.Messages[0].Text)
			require.Equal(t, "user", snapshot.Messages[1].Role)
			require.Equal(t, "tool_call", snapshot.Messages[2].Type)
			require.Equal(t, "tool", snapshot.Messages[3].Role)
			require.Equal(t, "c1", snapshot.Messages[3].CallID)
			require.Equal(t, "assistant", snapshot.Messages[4].Role)
		})
	}
}

func TestCyberAuditConversationKeepsExistingRawTextAndListPrivacy(t *testing.T) {
	body := []byte(`{"messages":[{"role":"user","content":"first"},{"role":"assistant","content":"private reply"},{"role":"user","content":"latest"}]}`)
	audit := ExtractCyberPolicyAuditInput(ContentModerationProtocolOpenAIChat, body)
	require.Equal(t, "latest", audit.Text)
	require.Len(t, parseAuditConversation(t, audit.ConversationJSON).Messages, 3)
	stored := contentModerationRawInput(ContentModerationActionCyberPolicy, audit)
	require.Equal(t, audit.ConversationJSON, stored.ConversationJSON)
	logJSON, err := json.Marshal(ContentModerationLog{InputRaw: stored.Text, InputConversation: stored.ConversationJSON})
	require.NoError(t, err)
	require.NotContains(t, string(logJSON), "private reply")
	require.NotContains(t, string(logJSON), "input_conversation")
	require.NotContains(t, string(logJSON), "latest")
}

func TestCyberAuditConversationReachesStoredLogWithoutReplacingRawText(t *testing.T) {
	repo := &banCountArgsTestRepo{}
	settings := &contentModerationRuntimeSettingRepo{values: map[string]string{
		SettingKeyRiskControlEnabled:      "true",
		SettingKeyContentModerationConfig: `{"all_groups":true,"cyber_policy_exclude_from_ban_count":true,"email_on_hit":false}`,
	}}
	svc := &ContentModerationService{settingRepo: settings, repo: repo}
	audit := ExtractCyberPolicyAuditInput(ContentModerationProtocolOpenAIChat,
		[]byte(`{"messages":[{"role":"user","content":"original question"},{"role":"assistant","content":"existing answer"}]}`))
	err := svc.RecordCyberPolicyEvent(context.Background(), CyberPolicyRecordInput{
		UserID: 1, Model: "gpt-5", RawInput: audit.Text,
		RawInputTruncated: audit.Truncated, RawInputOriginalLength: audit.OriginalLength,
		ConversationJSON: audit.ConversationJSON,
	})
	require.NoError(t, err)
	logs := repo.snapshotLogs()
	require.Len(t, logs, 1)
	require.Equal(t, "original question", logs[0].InputRaw)
	require.Equal(t, audit.ConversationJSON, logs[0].InputConversation)
	require.Len(t, parseAuditConversation(t, logs[0].InputConversation).Messages, 2)
}

func TestCyberAuditConversationBoundsAndRetainsLatestMessages(t *testing.T) {
	messages := make([]map[string]string, 1000)
	for index := range messages {
		messages[index] = map[string]string{"role": "user", "content": fmt.Sprintf("message-%d", index)}
	}
	body, err := json.Marshal(map[string]any{"input": messages})
	require.NoError(t, err)
	snapshot := parseAuditConversation(t, buildCyberAuditConversation(ContentModerationProtocolOpenAIResponses, body))
	require.True(t, snapshot.Truncated)
	require.Len(t, snapshot.Messages, maxAuditConversationMessages)
	require.Equal(t, "message-872", snapshot.Messages[0].Text)
	require.Equal(t, "message-999", snapshot.Messages[len(snapshot.Messages)-1].Text)

	for index := range messages[:20] {
		messages[index]["content"] = strings.Repeat("界", 10000)
	}
	body, err = json.Marshal(map[string]any{"input": messages[:20]})
	require.NoError(t, err)
	encoded := buildCyberAuditConversation(ContentModerationProtocolOpenAIResponses, body)
	require.LessOrEqual(t, len(encoded), maxAuditConversationJSONBytes)
	snapshot = parseAuditConversation(t, encoded)
	count := 0
	for _, message := range snapshot.Messages {
		require.True(t, utf8.ValidString(message.Text))
		require.LessOrEqual(t, utf8.RuneCountInString(message.Text), 4096)
		count += utf8.RuneCountInString(message.Text)
	}
	require.LessOrEqual(t, count, maxAuditConversationTextRunes)
	require.True(t, snapshot.Truncated)
}

func TestCyberAuditConversationOversizedAndInvalidInputs(t *testing.T) {
	require.Empty(t, buildCyberAuditConversation("", []byte("{broken")))
	value := buildCyberAuditConversation("", []byte(strings.Repeat("x", maxAuditConversationBodyBytes+1)))
	snapshot := parseAuditConversation(t, value)
	require.Equal(t, "unknown", snapshot.Protocol)
	require.True(t, snapshot.Truncated)
	require.Empty(t, snapshot.Messages)
	require.Empty(t, normalizeAuditConversation(strings.Repeat("x", maxAuditConversationJSONBytes+1)))
	require.Empty(t, normalizeAuditConversation("{broken"))
}

func TestCyberAuditConversationDoesNotFetchMediaOrInventPriorTurns(t *testing.T) {
	body := []byte(`{"previous_response_id":"not-fetched","input":[{"type":"function_call_output","call_id":"c2","output":"new result"},{"role":"user","content":[{"type":"input_image","image_url":"http://127.0.0.1/private"},{"type":"input_text","text":"<script>alert(1)</script>"}]}]}`)
	snapshot := parseAuditConversation(t, buildCyberAuditConversation(ContentModerationProtocolOpenAIResponses, body))
	require.Len(t, snapshot.Messages, 3)
	require.Equal(t, "tool", snapshot.Messages[0].Role)
	require.Equal(t, "[non-text content omitted]", snapshot.Messages[1].Text)
	require.Equal(t, "<script>alert(1)</script>", snapshot.Messages[2].Text)
	require.True(t, snapshot.Truncated)
}

func TestCyberAuditConversationPreservesToolSearchSiblingFields(t *testing.T) {
	body := []byte(`{"input":[{"type":"tool_search_output","call_id":"c1","output":"result","tools":[{"name":"inspect"}]}]}`)
	snapshot := parseAuditConversation(t, buildCyberAuditConversation(ContentModerationProtocolOpenAIResponses, body))
	require.Len(t, snapshot.Messages, 2)
	require.Equal(t, "result", snapshot.Messages[0].Text)
	require.JSONEq(t, `[{"name":"inspect"}]`, snapshot.Messages[1].Text)
	require.Equal(t, snapshot.Messages[0].CallID, snapshot.Messages[1].CallID)
}
