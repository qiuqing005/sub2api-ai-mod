package apicompat

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestResponsesToAnthropicRequest_OutputBudget(t *testing.T) {
	models := []struct {
		model       string
		wantDefault int
	}{
		{"claude-opus-5-5", 128000},
		{"claude-sonnet-5-5", 128000},
		{"claude-opus-5-6", 128000},
		{"anthropic/claude-sonnet-5.6", 128000},
		{"anthropic/claude-opus-5.5", 128000},
		{"models/claude-sonnet-5-5", 128000},
		{"claude-opus-5-5-thinking", 128000},
		{"claude-opus-5-5-20260922", 128000},
		{"claude-opus-5", 8192},
		{"claude-sonnet-4-5-20250929", 8192},
		{"claude-3-5-sonnet-latest", 8192},
		{"claude-haiku-4-5-20251001", 8192},
		{"deepseek-v4-pro", 8192},
		{"unknown-model", 8192},
	}
	for _, model := range models {
		t.Run(model.model, func(t *testing.T) {
			for _, limit := range []int{0, -1, 1, 8192, 16000, 128000} {
				t.Run(fmt.Sprintf("limit=%d", limit), func(t *testing.T) {
					req := &ResponsesRequest{Model: model.model, Input: json.RawMessage(`"continue"`)}
					if limit != 0 {
						req.MaxOutputTokens = &limit
					}
					converted, err := ResponsesToAnthropicRequest(req)
					require.NoError(t, err)
					want := model.wantDefault
					if limit > 0 {
						want = limit
					}
					require.Equal(t, want, converted.MaxTokens)
				})
			}
		})
	}
}

func TestResponsesToAnthropicRequest_Claude55OutputBudgetThinking(t *testing.T) {
	for _, model := range []string{"claude-opus-5-5", "claude-sonnet-5-5"} {
		for _, effort := range []string{"low", "medium", "high", "xhigh", "max"} {
			t.Run(model+"/"+effort, func(t *testing.T) {
				req := &ResponsesRequest{
					Model: model, Input: json.RawMessage(`"continue"`),
					Reasoning: &ResponsesReasoning{Effort: effort},
				}
				converted, err := ResponsesToAnthropicRequest(req)
				require.NoError(t, err)
				require.Equal(t, 128000, converted.MaxTokens)
				require.Equal(t, "adaptive", converted.Thinking.Type)
				require.Zero(t, converted.Thinking.BudgetTokens)
				require.Equal(t, effort, converted.OutputConfig.Effort)
			})
		}
	}
}

func TestChatToResponsesToAnthropic_Claude55OutputBudget(t *testing.T) {
	for _, model := range []string{"claude-opus-5-5", "claude-sonnet-5-5"} {
		for _, field := range []string{"omitted", "max_tokens", "max_completion_tokens"} {
			t.Run(model+"/"+field, func(t *testing.T) {
				req := &ChatCompletionsRequest{
					Model:    model,
					Messages: []ChatMessage{{Role: "user", Content: json.RawMessage(`"continue"`)}},
				}
				want := 128000
				explicit := 8192
				switch field {
				case "max_tokens":
					req.MaxTokens, want = &explicit, explicit
				case "max_completion_tokens":
					req.MaxCompletionTokens, want = &explicit, explicit
				}
				responses, err := ChatCompletionsToResponses(req)
				require.NoError(t, err)
				converted, err := ResponsesToAnthropicRequest(responses)
				require.NoError(t, err)
				require.Equal(t, want, converted.MaxTokens)
			})
		}
	}
}
