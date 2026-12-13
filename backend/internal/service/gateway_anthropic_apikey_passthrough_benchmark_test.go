package service

import (
	"strings"
	"testing"
)

func BenchmarkAnthropicStreamTextUsage(b *testing.B) {
	for _, size := range []int{64, 4096} {
		data := `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"` + strings.Repeat("x", size) + `"}}`
		b.Run(map[int]string{64: "64B", 4096: "4KiB"}[size], func(b *testing.B) {
			u := ClaudeUsage{InputTokens: 100}
			for b.Loop() {
				parseSSEUsagePassthrough(data, &u, "claude")
			}
			if u.InputTokens != 100 {
				b.Fatal("text delta changed usage")
			}
		})
	}
}

func TestPassthroughUsageOnNonstandardEvents(t *testing.T) {
	for _, data := range []string{
		`{"type":"content_block_delta","message":{"\u0075sage":{"cached_tokens":77}}}`,
		`{"type":"message_delta","usage":null,"message":{"usage":{"cached_tokens":77}}}`,
		`{"type":"extra","usage":{"cached_tokens":77}}`,
	} {
		var usage ClaudeUsage
		parseSSEUsagePassthrough(data, &usage)
		if usage.CacheReadInputTokens != 77 {
			t.Fatalf("missing cached tokens for %s", data)
		}
	}
}

func BenchmarkGatewayService_ParseSSEUsage_MessageStart(b *testing.B) {
	svc := &GatewayService{}
	data := `{"type":"message_start","message":{"usage":{"input_tokens":123,"cache_creation_input_tokens":45,"cache_read_input_tokens":6,"cached_tokens":6,"cache_creation":{"ephemeral_5m_input_tokens":20,"ephemeral_1h_input_tokens":25}}}}`
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		usage := &ClaudeUsage{}
		svc.parseSSEUsage(data, usage)
	}
}

func BenchmarkGatewayService_ParseSSEUsagePassthrough_MessageStart(b *testing.B) {
	data := `{"type":"message_start","message":{"usage":{"input_tokens":123,"cache_creation_input_tokens":45,"cache_read_input_tokens":6,"cached_tokens":6,"cache_creation":{"ephemeral_5m_input_tokens":20,"ephemeral_1h_input_tokens":25}}}}`
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		usage := &ClaudeUsage{}
		parseSSEUsagePassthrough(data, usage)
	}
}

func BenchmarkGatewayService_ParseSSEUsage_MessageDelta(b *testing.B) {
	svc := &GatewayService{}
	data := `{"type":"message_delta","usage":{"output_tokens":456,"cache_creation_input_tokens":30,"cache_read_input_tokens":7,"cached_tokens":7,"cache_creation":{"ephemeral_5m_input_tokens":10,"ephemeral_1h_input_tokens":20}}}`
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		usage := &ClaudeUsage{}
		svc.parseSSEUsage(data, usage)
	}
}

func BenchmarkGatewayService_ParseSSEUsagePassthrough_MessageDelta(b *testing.B) {
	data := `{"type":"message_delta","usage":{"output_tokens":456,"cache_creation_input_tokens":30,"cache_read_input_tokens":7,"cached_tokens":7,"cache_creation":{"ephemeral_5m_input_tokens":10,"ephemeral_1h_input_tokens":20}}}`
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		usage := &ClaudeUsage{}
		parseSSEUsagePassthrough(data, usage)
	}
}

func BenchmarkParseClaudeUsageFromResponseBody(b *testing.B) {
	body := []byte(`{"id":"msg_123","type":"message","usage":{"input_tokens":123,"output_tokens":456,"cache_creation_input_tokens":45,"cache_read_input_tokens":6,"cached_tokens":6,"cache_creation":{"ephemeral_5m_input_tokens":20,"ephemeral_1h_input_tokens":25}}}`)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = parseClaudeUsageFromResponseBody(body)
	}
}
