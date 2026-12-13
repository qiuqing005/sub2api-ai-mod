package service

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type cyberRawTestRepo struct {
	contentModerationTestRepo
	input   *ContentModerationLogInput
	cutoffs []time.Time
	count   int64
}

func (r *cyberRawTestRepo) GetLogInput(context.Context, int64) (*ContentModerationLogInput, error) {
	value := *r.input
	return &value, nil
}
func (r *cyberRawTestRepo) CleanupExpiredCyberRawInput(_ context.Context, before time.Time) (int64, error) {
	r.cutoffs = append(r.cutoffs, before)
	return r.count, nil
}

func TestCyberRawRetentionDefaultsAndBatchBudget(t *testing.T) {
	cfg, err := parseContentModerationConfig(`{}`)
	require.NoError(t, err)
	require.Equal(t, 7, cfg.CyberRawRetentionDays)
	require.Zero(t, cfg.ConversationTextLimit)
	settings := &contentModerationRuntimeSettingRepo{values: map[string]string{SettingKeyContentModerationConfig: `{}`}}
	repo := &cyberRawTestRepo{count: 128}
	svc := &ContentModerationService{repo: repo, settingRepo: settings}
	now := time.Date(2026, 9, 10, 12, 30, 0, 0, time.UTC)
	require.NoError(t, svc.cleanupCyberRawOnce(context.Background(), now))
	require.Len(t, repo.cutoffs, 4)
	for _, cutoff := range repo.cutoffs {
		require.Equal(t, now.Add(-7*24*time.Hour), cutoff)
	}
	settings.values[SettingKeyContentModerationConfig] = `{"cyber_raw_retention_days":0}`
	require.NoError(t, svc.cleanupCyberRawOnce(context.Background(), now))
	require.Len(t, repo.cutoffs, 4)
}

func TestCyberRawRetentionReadExpiryDoesNotChangeOtherActions(t *testing.T) {
	settings := &contentModerationRuntimeSettingRepo{values: map[string]string{SettingKeyContentModerationConfig: `{"conversation_text_limit":24}`}}
	for _, action := range []string{"cyber_policy", "keyword_block"} {
		for _, age := range []time.Duration{6 * 24 * time.Hour, 8 * 24 * time.Hour} {
			repo := &cyberRawTestRepo{input: &ContentModerationLogInput{
				ID: 5, Action: action, CreatedAt: time.Now().Add(-age), IsRaw: true,
				Content: `{"input":"original text"}`, FullRequest: true, Endpoint: "/v1/responses",
			}}
			svc := &ContentModerationService{repo: repo, settingRepo: settings}
			input, err := svc.GetLogInput(context.Background(), 5)
			require.NoError(t, err)
			require.Equal(t, 24, input.TextLimit)
			if action == "cyber_policy" && age > 7*24*time.Hour {
				require.Empty(t, input.Content)
				require.Empty(t, input.ConversationJSON)
				require.NotNil(t, input.PurgedAt)
				require.False(t, input.IsRaw)
			} else {
				require.Empty(t, input.Content)
				require.True(t, input.RawDeferred)
				require.Contains(t, input.ConversationJSON, "original text")
				raw, err := svc.GetLogInputRaw(context.Background(), 5)
				require.NoError(t, err)
				require.Contains(t, raw.Content, "original text")
				require.Empty(t, raw.ConversationJSON)
			}
		}
	}
}

func TestCyberRawFullRequestSurvivesPreviewAndMessageLimits(t *testing.T) {
	messages := make([]map[string]string, 140)
	for i := range messages {
		messages[i] = map[string]string{"role": "user", "content": strings.Repeat("文", 5000)}
	}
	messages[139]["content"] += "FINAL-EVIDENCE"
	raw, err := json.Marshal(map[string]any{"instructions": "original instructions", "input": messages})
	require.NoError(t, err)
	audit := ExtractCyberPolicyAuditInput(ContentModerationProtocolOpenAIResponses, raw)
	require.Equal(t, string(raw), audit.FullText)
	complete := parseAuditConversation(t, buildCyberAuditConversationFull(ContentModerationProtocolOpenAIResponses, raw))
	require.Len(t, complete.Messages, 141)
	require.Equal(t, "original instructions", complete.Messages[0].Text)
	require.True(t, strings.HasSuffix(complete.Messages[140].Text, "FINAL-EVIDENCE"))
	require.False(t, complete.Truncated)
	huge := []byte(`{"input":"` + strings.Repeat("a", maxContentModerationAuditBodyBytes+1) + `END"}`)
	require.Equal(t, string(huge), ExtractCyberPolicyAuditInput(ContentModerationProtocolOpenAIResponses, huge).FullText)
}

func TestCyberRawFullRequestReachesLogAndNotListJSON(t *testing.T) {
	settings := &contentModerationRuntimeSettingRepo{values: map[string]string{
		SettingKeyRiskControlEnabled:      "true",
		SettingKeyContentModerationConfig: `{"all_groups":true,"cyber_policy_exclude_from_ban_count":true,"email_on_hit":false}`,
	}}
	repo := &cyberRawTestRepo{}
	svc := &ContentModerationService{settingRepo: settings, repo: repo}
	when := time.Now().Add(-time.Hour)
	require.NoError(t, svc.RecordCyberPolicyEvent(context.Background(), CyberPolicyRecordInput{
		UserID: 1, RawInput: "preview", RawInputFull: `{"input":"UNREDACTED-EVIDENCE"}`, OccurredAt: when,
	}))
	logs := repo.snapshotLogs()
	require.Len(t, logs, 1)
	require.Equal(t, when, logs[0].CreatedAt)
	require.Contains(t, logs[0].InputRawFull, "UNREDACTED-EVIDENCE")
	listJSON, err := json.Marshal(logs)
	require.NoError(t, err)
	require.NotContains(t, string(listJSON), "UNREDACTED-EVIDENCE")
}
