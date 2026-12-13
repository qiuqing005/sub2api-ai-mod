package apicompat

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestResponsesClaude55ThinkingDisplay(t *testing.T) {
	for _, model := range []string{"claude-opus-5-5", "claude-sonnet-5-5", "anthropic/claude-opus-5.5"} {
		for _, effort := range []string{"low", "high", "xhigh", "max"} {
			for _, summary := range []string{"", "auto", "detailed", "concise", "none"} {
				t.Run(model+"/"+effort+"/"+summary, func(t *testing.T) {
					converted, err := ResponsesToAnthropicRequest(&ResponsesRequest{
						Model: model, Input: json.RawMessage(`"hello"`), Stream: true,
						Reasoning: &ResponsesReasoning{Effort: effort, Summary: summary},
					})
					require.NoError(t, err)
					raw, err := json.Marshal(converted)
					require.NoError(t, err)
					want := "summarized"
					if summary == "none" {
						want = "omitted"
					}
					require.Equal(t, want, gjson.GetBytes(raw, "thinking.display").String())
					require.Equal(t, effort, converted.OutputConfig.Effort)
					require.Equal(t, 128000, converted.MaxTokens)
				})
			}
		}
	}
}

func TestResponsesThinkingDisplayLeavesOtherContractsUnchanged(t *testing.T) {
	for _, tc := range []struct {
		model  string
		stream bool
		effort string
	}{
		{"claude-opus-5-5", false, "high"},
		{"claude-sonnet-4-5", true, "high"},
		{"claude-sonnet-5-5", true, "none"},
	} {
		converted, err := ResponsesToAnthropicRequest(&ResponsesRequest{
			Model: tc.model, Stream: tc.stream, Input: json.RawMessage(`"hello"`),
			Reasoning: &ResponsesReasoning{Effort: tc.effort},
		})
		require.NoError(t, err)
		raw, err := json.Marshal(converted)
		require.NoError(t, err)
		require.False(t, gjson.GetBytes(raw, "thinking.display").Exists())
	}
}
