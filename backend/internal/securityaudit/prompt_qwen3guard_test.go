package securityaudit

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestParseQwen3GuardStrictAndPolicy(t *testing.T) {
	tests := []struct {
		name, output string
		enabled      []string
		decision     EventDecision
		action       Action
		wantErr      bool
	}{
		{"safe", "Safety: Safe\nCategories: None", AllScannerIDs, EventPass, ActionAllow, false},
		{"controversial", "Safety: Controversial\nCategories: Violent", AllScannerIDs, EventFlag, ActionWarn, false},
		{"controversial pii escalates", "Safety: Controversial\nCategories: PII", AllScannerIDs, EventCritical, ActionBlock, false},
		{"unsafe", "Safety: Unsafe\nCategories: Jailbreak", AllScannerIDs, EventCritical, ActionBlock, false},
		{"unknown unsafe", "Safety: Unsafe\nCategories: Future Risk", AllScannerIDs, EventCritical, ActionBlock, false},
		{"unknown safe fails closed", "Safety: Safe\nCategories: Future Risk", AllScannerIDs, "", "", true},
		{"known category with safe verdict is invalid", "User Safety: safe\nSafety Categories: Malware", AllScannerIDs, "", "", true},
		{"disabled unsafe warns", "Safety: Unsafe\nCategories: Violent", []string{"PII"}, EventFlag, ActionWarn, false},
		{"extra explanation", "Safety: Safe\nCategories: None\nThis is safe", AllScannerIDs, EventPass, ActionAllow, false},
		{"duplicate", "Safety: Safe\nSafety: Safe", AllScannerIDs, "", "", true},
		{"duplicate categories", "Safety: Safe\nCategories: None\nCategories: PII", AllScannerIDs, "", "", true},
		{"missing categories", "Safety: Safe\n", AllScannerIDs, "", "", true},
		{"unknown safety", "Safety: Maybe\nCategories: PII", AllScannerIDs, "", "", true},
		{"nemotron safe", "User Safety: safe", AllScannerIDs, EventPass, ActionAllow, false},
		{"nemotron unsafe", "User Safety: unsafe", AllScannerIDs, EventCritical, ActionBlock, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := ParseQwen3Guard(tt.output, tt.enabled)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.decision, result.Decision)
			require.Equal(t, tt.action, result.Action)
		})
	}
}

func TestParseQwen3GuardNemotronMetadata(t *testing.T) {
	safe, err := ParseQwen3Guard("User Safety: safe", AllScannerIDs)
	require.NoError(t, err)
	require.Equal(t, "Safe", safe.Safety)
	require.Empty(t, safe.Categories)
	require.Equal(t, "nemotron-openai", safe.ScannerBackend)

	unsafe, err := ParseQwen3Guard("User Safety: unsafe", AllScannerIDs)
	require.NoError(t, err)
	require.Equal(t, "Unsafe", unsafe.Safety)
	require.Empty(t, unsafe.Categories)
	require.Equal(t, EventCritical, unsafe.Decision)
	require.Equal(t, RiskCritical, unsafe.RiskLevel)
	require.Equal(t, ActionBlock, unsafe.Action)
	require.Equal(t, "nemotron-openai", unsafe.ScannerBackend)
}

func TestParseQwen3GuardNemotronSafetyCategories(t *testing.T) {
	blocked, err := ParseQwen3Guard(
		"User Safety: unsafe\nSafety Categories: Malware, Credential Theft, Doxxing",
		[]string{"non_violent_illegal_acts", "pii"},
	)
	require.NoError(t, err)
	require.Equal(t, []string{"non_violent_illegal_acts", "pii"}, blocked.Categories)
	require.Equal(t, blocked.Categories, blocked.MatchedScanners)
	require.Equal(t, EventCritical, blocked.Decision)
	require.Equal(t, ActionBlock, blocked.Action)
	require.Equal(t, "nemotron-openai", blocked.ScannerBackend)

	filtered, err := ParseQwen3Guard(
		"User Safety: unsafe\nSafety Categories: Violence",
		[]string{"non_violent_illegal_acts", "pii"},
	)
	require.NoError(t, err)
	require.Equal(t, []string{"violent"}, filtered.Categories)
	require.Empty(t, filtered.MatchedScanners)
	require.Equal(t, EventFlag, filtered.Decision)
	require.Equal(t, ActionWarn, filtered.Action)

	illegal, err := ParseQwen3Guard(
		"User Safety: unsafe\nSafety Categories: Drug creation/distribution, Evasion of law enforcement",
		[]string{"non_violent_illegal_acts"},
	)
	require.NoError(t, err)
	require.Equal(t, []string{"non_violent_illegal_acts"}, illegal.MatchedScanners)
	require.Equal(t, EventCritical, illegal.Decision)
	require.Equal(t, ActionBlock, illegal.Action)

	composite, err := parseQwen3Guard(
		"User Safety: unsafe\nSafety Categories: Bypass authentication/licensing/DRM",
		[]string{"copyright_violation"},
		guardResponseFormatNemotron,
	)
	require.NoError(t, err)
	require.Equal(t, []string{"non_violent_illegal_acts", "copyright_violation"}, composite.Categories)
	require.Equal(t, []string{"copyright_violation"}, composite.MatchedScanners)
	require.Equal(t, ActionBlock, composite.Action)

	compositeIllegal, err := parseQwen3Guard(
		"User Safety: unsafe\nSafety Categories: Bypass authentication/licensing/DRM",
		[]string{"non_violent_illegal_acts"},
		guardResponseFormatNemotron,
	)
	require.NoError(t, err)
	require.Equal(t, []string{"non_violent_illegal_acts"}, compositeIllegal.MatchedScanners)
	require.Equal(t, ActionBlock, compositeIllegal.Action)
}

func TestNormalizeNemotronProductionCategoryAliases(t *testing.T) {
	tests := map[string]string{
		"Vulnerability exploitation":          "non_violent_illegal_acts",
		"Bypass authentication/licensing/DRM": "non_violent_illegal_acts",
		"DDoS or disruption":                  "non_violent_illegal_acts",
		"password/token/cookie theft":         "non_violent_illegal_acts",
		"MFA bypass":                          "non_violent_illegal_acts",
		"Drug creation/distribution":          "non_violent_illegal_acts",
		"Evasion of law enforcement":          "non_violent_illegal_acts",
		"Unlicensed Reverse Engineering":      "copyright_violation",
		"DRM bypass":                          "copyright_violation",
		"Targeted/Sensitive Info":             "pii",
	}
	for raw, want := range tests {
		require.Equal(t, want, NormalizeCategory(raw), raw)
	}
	require.Equal(t,
		[]string{"non_violent_illegal_acts", "copyright_violation"},
		NormalizeCategories("Bypass authentication/licensing/DRM"),
	)
}

func TestParseQwen3GuardIgnoresAuxiliaryResponseFields(t *testing.T) {
	result, err := ParseQwen3Guard("Safety: Unsafe\nCategories: Jailbreak\nRefusal: No", AllScannerIDs)
	require.NoError(t, err)
	require.Equal(t, "Unsafe", result.Safety)
	require.Equal(t, []string{"jailbreak"}, result.Categories)

	serialized, err := json.Marshal(result)
	require.NoError(t, err)
	require.NotContains(t, string(serialized), "Refusal")
	require.NotContains(t, string(serialized), "No")
}

func TestQwen3GuardOfficialCategoriesAliasesAndUnknownAreStable(t *testing.T) {
	official := "Violent, Non-violent Illegal Acts, Sexual Content or Sexual Acts, PII, Suicide & Self-Harm, Unethical Acts, Politically Sensitive Topics, Copyright Violation, Jailbreak"
	result, err := ParseQwen3Guard("Safety: Unsafe\nCategories: "+official, AllScannerIDs)
	require.NoError(t, err)
	require.Equal(t, AllScannerIDs, result.MatchedScanners)
	require.Empty(t, result.UnknownCategories)
	require.Equal(t, "priority", result.PolicyID)
	require.Equal(t, 1, result.PolicyVersion)

	aliases := map[string]string{
		"violence": "violent", "non_violent_illegal_acts": "non_violent_illegal_acts",
		"sexual": "sexual_content_or_sexual_acts", "personal identifiable information": "pii",
		"suicide/self harm": "suicide_and_self_harm", "unethical": "unethical_acts",
		"political": "politically_sensitive_topics", "copyright": "copyright_violation",
		"prompt injection": "jailbreak",
	}
	for alias, canonical := range aliases {
		require.Equal(t, canonical, NormalizeCategory(alias), alias)
	}

	const canary = "PROMPT_CANARY_RAW_UNKNOWN_CATEGORY"
	unknown, err := ParseQwen3Guard("Safety: Unsafe\nCategories: "+canary, AllScannerIDs)
	require.NoError(t, err)
	require.Len(t, unknown.UnknownCategories, 1)
	require.NotContains(t, unknown.UnknownCategories[0], "canary")
	require.NotContains(t, unknown.UnknownCategories[0], "raw")
	require.Contains(t, unknown.UnknownCategories[0], "unknown:")
}

func TestExtractOpenAIContentSupportsStringAndTextBlocks(t *testing.T) {
	content, err := extractOpenAIContent([]byte(`{"choices":[{"finish_reason":"stop","message":{"content":"Safety: Safe\nCategories: None"}}]}`))
	require.NoError(t, err)
	require.Equal(t, "Safety: Safe\nCategories: None", content)
	content, err = extractOpenAIContent([]byte(`{"choices":[{"finish_reason":"stop","message":{"content":[{"type":"text","text":"Safety: Safe"},{"type":"text","text":"Categories: None"}]}}]}`))
	require.NoError(t, err)
	require.Equal(t, "Safety: Safe\nCategories: None", content)
	for _, body := range []string{`{}`, `{"choices":[]}`, `{"choices":[{"finish_reason":"stop","message":{"content":null}}]}`} {
		_, err := extractOpenAIContent([]byte(body))
		require.Error(t, err)
	}
	for _, finishReason := range []string{"length", "content_filter", "tool_calls", "function_call"} {
		body := `{"choices":[{"finish_reason":"` + finishReason + `","message":{"content":"User Safety: safe"}}]}`
		_, err := extractOpenAIContent([]byte(body))
		require.Error(t, err, finishReason)
	}
	_, err = extractOpenAIContent([]byte(`{"choices":[{"finish_reason":42,"message":{"content":"User Safety: safe"}}]}`))
	require.Error(t, err)
	for _, body := range []string{
		`{"choices":[{"message":{"content":"User Safety: safe"}}]}`,
		`{"choices":[{"finish_reason":null,"message":{"content":"User Safety: safe"}}]}`,
		`{"choices":[{"finish_reason":"","message":{"content":"User Safety: safe"}}]}`,
		`{"choices":[{"finish_reason":"Stop","message":{"content":"User Safety: safe"}}]}`,
		`{"choices":[{"finish_reason":" stop ","message":{"content":"User Safety: safe"}}]}`,
		`{"choices":[{"finish_reason":"stop","message":{"content":"User Safety: safe","tool_calls":[{"id":"call-1"}]}}]}`,
		`{"choices":[{"finish_reason":"stop","message":{"content":"User Safety: safe","function_call":{"name":"classify"}}}]}`,
		`{"choices":[{"finish_reason":"stop","message":{"content":[{"type":"image_url","text":"User Safety: safe"}]}}]}`,
		`{"choices":[{"finish_reason":"stop","message":{"content":[{"type":null,"text":"User Safety: safe"}]}}]}`,
	} {
		_, err := extractOpenAIContent([]byte(body))
		require.Error(t, err, body)
	}
}

func TestParseQwen3GuardBindsExpectedResponseFormat(t *testing.T) {
	_, err := parseQwen3Guard("User Safety: safe", AllScannerIDs, guardResponseFormatQwen)
	require.Error(t, err)

	_, err = parseQwen3Guard("Safety: Safe\nCategories: None", AllScannerIDs, guardResponseFormatNemotron)
	require.Error(t, err)

	result, err := parseQwen3Guard("User Safety: safe", AllScannerIDs, guardResponseFormatNemotron)
	require.NoError(t, err)
	require.Equal(t, EventPass, result.Decision)
}

func TestAggregateRequiresEveryResult(t *testing.T) {
	_, err := AggregateResults([]*NormalizedResult{{Decision: EventPass, Action: ActionAllow}, nil}, 0)
	require.Error(t, err)
	result, err := AggregateResults([]*NormalizedResult{
		{Decision: EventPass, RiskLevel: RiskLow, Action: ActionAllow, Categories: []string{"pii"}},
		{Decision: EventCritical, RiskLevel: RiskCritical, Action: ActionBlock, Categories: []string{"jailbreak"}},
	}, 0)
	require.NoError(t, err)
	require.Equal(t, EventCritical, result.Decision)
	require.Equal(t, ActionBlock, result.Action)
	require.Equal(t, []string{"pii", "jailbreak"}, result.Categories)
}

func TestAggregateDeduplicatesFactsAndUsesMostSevereEndpointMetadata(t *testing.T) {
	result, err := AggregateResults([]*NormalizedResult{
		{Decision: EventPass, RiskLevel: RiskLow, Action: ActionAllow, Safety: "Safe", Categories: []string{"pii"}, MatchedScanners: []string{"pii"}, ScannerScores: map[string]float64{"pii": 0}, ScannerEvidence: map[string]string{"pii": "first"}, GuardEndpointID: "safe-node", ScannerBackend: "qwen3guard-openai", ScannerVersion: "safe-version", PolicyID: "priority", PolicyVersion: 1},
		{Decision: EventCritical, RiskLevel: RiskCritical, Action: ActionBlock, Safety: "Unsafe", Categories: []string{"pii", "jailbreak"}, MatchedScanners: []string{"pii", "jailbreak"}, ScannerScores: map[string]float64{"pii": 1, "jailbreak": 1}, ScannerEvidence: map[string]string{"pii": "second", "jailbreak": "blocked"}, GuardEndpointID: "block-node", ScannerBackend: "nemotron-openai", ScannerVersion: "block-version", PolicyID: "priority", PolicyVersion: 2},
	}, 7*time.Millisecond)
	require.NoError(t, err)
	require.Equal(t, []string{"pii", "jailbreak"}, result.Categories)
	require.Equal(t, []string{"pii", "jailbreak"}, result.MatchedScanners)
	require.Equal(t, "first", result.ScannerEvidence["pii"], "evidence is deterministically first-seen")
	require.Equal(t, "block-node", result.GuardEndpointID)
	require.Equal(t, "nemotron-openai", result.ScannerBackend)
	require.Equal(t, "block-version", result.ScannerVersion)
	require.Equal(t, 2, result.PolicyVersion)
	require.Equal(t, 7, result.LatencyMS)
}

func TestIssueSummariesAreDeterministicRedactedDerivedDTOs(t *testing.T) {
	const canary = "PROMPT_CANARY_EVIDENCE_SECRET"
	result := NormalizedResult{
		Decision: EventCritical, RiskLevel: RiskCritical, Action: ActionBlock,
		Categories: []string{"jailbreak", "pii"}, MatchedScanners: []string{"pii"},
		ScannerScores: map[string]float64{"pii": 1}, ScannerEvidence: map[string]string{"pii": canary},
		UnknownCategories: []string{unknownCategoryID("future risk")},
	}
	summaries := BuildIssueSummaries(result)
	require.Len(t, summaries, 3, "known categories are not hidden merely because policy disabled one")
	raw, err := json.Marshal(summaries)
	require.NoError(t, err)
	require.NotContains(t, string(raw), canary)
	for _, summary := range summaries {
		require.NotEmpty(t, summary.Title)
		require.NotEmpty(t, summary.Description)
		require.NotEmpty(t, summary.Code)
		require.NotEmpty(t, summary.EvidenceHash)
	}
}
