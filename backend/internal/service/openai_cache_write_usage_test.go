//go:build unit

package service

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/stretchr/testify/require"
)

func TestOpenAIExplicitCacheWrites(t *testing.T) {
	for _, tc := range []struct {
		name, fields                    string
		total, five, hour, half, twelve int
	}{
		{"creation details only", `"cache_creation":{"ephemeral_5m_input_tokens":7,"ephemeral_1h_input_tokens":11}`, 18, 7, 11, 0, 0},
		{"creation partial", `"cache_creation":{"ephemeral_1h_input_tokens":11}`, 11, 0, 11, 0, 0},
		{"creation placeholder", `"cache_creation_input_tokens":0,"cache_creation":{"ephemeral_1h_input_tokens":11}`, 11, 0, 11, 0, 0},
		{"creation with aggregate", `"cache_creation_input_tokens":20,"cache_creation":{"ephemeral_5m_input_tokens":7,"ephemeral_1h_input_tokens":11}`, 20, 7, 11, 0, 0},
		{"write details only", `"input_tokens_details":{"cache_write_tokens_details":{"ttl_30m_tokens":3,"ttl_12h_tokens":10}}`, 13, 0, 0, 3, 10},
		{"prompt alias", `"prompt_tokens_details":{"cache_write_input_tokens":13,"cache_write_tokens_details":{"ttl_30m_tokens":3,"ttl_12h_tokens":10}}`, 13, 0, 0, 3, 10},
		{"nested creation alias", `"input_tokens_details":{"cache_creation_input_tokens":6}`, 6, 0, 0, 0, 0},
		{"top level details", `"cache_write_tokens":13,"cache_write_tokens_details":{"ttl_30m_tokens":3,"ttl_12h_tokens":10}`, 13, 0, 0, 3, 10},
		{"flat creation", `"cache_creation_5m_tokens":7,"cache_creation_1h_tokens":11`, 18, 7, 11, 0, 0},
		{"flat write", `"cache_creation_30m_input_tokens":3,"cache_creation_12h_input_tokens":10`, 13, 0, 0, 3, 10},
		{"flat gateway fields", `"cache_creation_30m_tokens":3,"cache_creation_12h_tokens":10,"cache_creation_5m_tokens":0,"cache_creation_1h_tokens":0`, 13, 0, 0, 3, 10},
		{"flat gateway empty write split", `"cache_creation_30m_tokens":0,"cache_creation_12h_tokens":0,"cache_creation_5m_tokens":7,"cache_creation_1h_tokens":11`, 18, 7, 11, 0, 0},
		{"legacy aggregate", `"cache_write_tokens":"13"`, 13, 0, 0, 0, 0},
		{"duplicate lifetimes", `"cache_creation":{"ephemeral_5m_input_tokens":13},"input_tokens_details":{"cache_write_tokens_details":{"ttl_30m_tokens":3,"ttl_12h_tokens":10}}`, 13, 0, 0, 3, 10},
		{"split exceeds aggregate", `"cache_creation_input_tokens":8,"cache_creation":{"ephemeral_1h_input_tokens":10}`, 8, 0, 0, 0, 0},
		{"out of range split", `"cache_write_tokens_details":{"ttl_30m_tokens":2147483647,"ttl_12h_tokens":1}`, 0, 0, 0, 0, 0},
		{"aliases not added", `"cache_write_tokens":13,"cache_creation_input_tokens":13,"input_tokens_details":{"cache_write_tokens":13,"cache_write_tokens_details":{"ttl_30m_tokens":3,"ttl_12h_tokens":10}}`, 13, 0, 0, 3, 10},
		{"nested zero wins", `"cache_creation_input_tokens":22,"cache_creation":{"ephemeral_5m_input_tokens":22},"input_tokens_details":{"cache_write_tokens":0}`, 0, 0, 0, 0, 0},
		{"nested null skips to aggregate", `"cache_creation_input_tokens":80,"input_tokens_details":{"cache_write_input_tokens":null}`, 80, 0, 0, 0, 0},
		{"nested null skips to other alias", `"prompt_tokens_details":{"cache_write_tokens":null,"cache_creation_tokens":14}`, 14, 0, 0, 0, 0},
		{"null write split skips to creation", `"cache_write_tokens_details":null,"cache_creation":{"ephemeral_5m_input_tokens":9}`, 9, 9, 0, 0, 0},
		{"read and miss only", `"prompt_cache_hit_tokens":29,"prompt_cache_miss_tokens":71,"input_tokens_details":{"cached_tokens":29,"uncached_tokens":71}`, 0, 0, 0, 0, 0},
		{"malformed details", `"cache_write_tokens_details":{"ttl_30m_tokens":-3,"ttl_12h_tokens":10}`, 0, 0, 0, 0, 0},
		{"invalid count", `"cache_write_tokens":true`, 0, 0, 0, 0, 0},
		{"fractional count", `"cache_write_input_tokens":2.5`, 0, 0, 0, 0, 0},
		{"request ttl and cost only", `"prompt_cache_options":{"ttl":"12h"},"cache_creation_cost":3,"cache_write_price":5`, 0, 0, 0, 0, 0},
		{"incomplete write details", `"input_tokens_details":{"cache_write_tokens_details":{"ttl_12h_tokens":10}}`, 0, 0, 0, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := `{"input_tokens":100,"output_tokens":2,` + tc.fields + `}`
			check := func(t *testing.T, usage OpenAIUsage) {
				t.Helper()
				require.Equal(t, []int{tc.total, tc.five, tc.hour, tc.half, tc.twelve}, []int{
					usage.CacheCreationInputTokens, usage.CacheCreation5mTokens, usage.CacheCreation1hTokens,
					usage.CacheCreation30mInputTokens, usage.CacheCreation12hInputTokens,
				})
			}
			t.Run("json", func(t *testing.T) {
				usage, ok := extractOpenAIUsageFromJSONBytes([]byte(`{"data":{"response":{"usage":` + raw + `}}}`))
				require.True(t, ok)
				check(t, usage)
			})
			t.Run("compat", func(t *testing.T) {
				var usage apicompat.ResponsesUsage
				require.NoError(t, json.Unmarshal([]byte(raw), &usage))
				check(t, copyOpenAIUsageFromResponsesUsage(&usage))
			})
		})
	}
}

func TestGatewayExplicitCacheWriteAliases(t *testing.T) {
	for _, tc := range []struct {
		fields string
		want   int
	}{
		{`"cache_write_input_tokens":9`, 9},
		{`"cache_write_tokens":9`, 9},
		{`"cache_creation_tokens":9`, 9},
		{`"prompt_tokens_details":{"cache_write_tokens":9}`, 9},
		{`"input_tokens_details":{"cache_creation_tokens":9}`, 9},
		{`"cache_creation_input_tokens":4,"cache_write_tokens":9`, 4},
		{`"prompt_cache_hit_tokens":30,"prompt_cache_miss_tokens":70`, 0},
		{`"prompt_cache_hit_tokens":30,"prompt_cache_miss_tokens":70,"cache_write_tokens":20`, 20},
	} {
		t.Run(tc.fields, func(t *testing.T) {
			raw := `{"prompt_tokens":100,"cache_read_input_tokens":30,` + tc.fields + `}`
			var decoded apicompat.AnthropicUsage
			require.NoError(t, json.Unmarshal([]byte(raw), &decoded))
			var typed, stream, pass, delta ClaudeUsage
			mergeAnthropicUsage(&typed, decoded)
			event := `{"type":"message_start","message":{"usage":` + raw + `}}`
			(&GatewayService{}).parseSSEUsage(event, &stream)
			(&GatewayService{}).parseSSEUsage(`{"type":"message_delta","usage":`+raw+`}`, &delta)
			parseSSEUsagePassthrough(event, &pass)
			body := parseClaudeUsageFromResponseBody([]byte(`{"usage":` + raw + `}`))
			for name, u := range map[string]*ClaudeUsage{"typed": &typed, "stream": &stream, "delta": &delta, "pass": &pass, "body": body} {
				require.Equal(t, tc.want, u.CacheCreationInputTokens, name)
				require.Equal(t, 30, u.CacheReadInputTokens, name)
				require.Equal(t, 70-tc.want, u.InputTokens, name)
			}
		})
	}
}

func TestOpenAIExplicitCacheWriteStreamRecord(t *testing.T) {
	repo := &openAIRecordUsageLogRepoStub{inserted: true}
	svc := newOpenAIRecordUsageServiceForTest(repo, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, nil)
	var usage OpenAIUsage
	for range 2 {
		svc.parseSSEUsage(`{"type":"response.in_progress","response":{"usage":{"input_tokens":100,"input_tokens_details":{"cached_tokens":30},"cache_creation":{"ephemeral_5m_input_tokens":7,"ephemeral_1h_input_tokens":11}}}}`, &usage)
	}
	svc.parseSSEUsage(`{"type":"response.completed","response":{"usage":{"input_tokens":0,"output_tokens":0}}}`, &usage)
	require.NoError(t, svc.RecordUsage(context.Background(), &OpenAIRecordUsageInput{
		Result: &OpenAIForwardResult{RequestID: "resp_cache", Model: "gpt-5.4", Usage: usage, Stream: true},
		APIKey: &APIKey{ID: 1}, User: &User{ID: 1}, Account: &Account{ID: 1, Platform: PlatformOpenAI},
	}))
	log := repo.lastLog
	require.NotNil(t, log)
	require.Equal(t, 18, log.CacheCreationTokens)
	require.Equal(t, 7, log.CacheCreation5mTokens)
	require.Equal(t, 11, log.CacheCreation1hTokens)
	require.Equal(t, 30, log.CacheReadTokens)
	require.Equal(t, 52, log.InputTokens)
}
