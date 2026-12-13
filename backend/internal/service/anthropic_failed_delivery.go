package service

import (
	"errors"
	"strconv"

	"github.com/tidwall/gjson"
)

// The passthrough writer already sent the complete upstream terminal frame.
var ErrUpstreamStreamErrorDelivered = errors.New("upstream error frame delivered")

// Preserve the provider's error mapping without making a committed stream retryable.
type CommittedAnthropicStreamError struct{ Failure *UpstreamFailoverError }

func (e *CommittedAnthropicStreamError) Error() string { return e.Failure.Error() }

// Only counters survive a frame; neither successful nor failed requests retain
// content. Usage snapshots can include hidden output or a message_start seed.
type anthropicDeliveryMeter struct {
	haveBase, visible, unknown bool
	base, proven               int
}

func reportedCount(v gjson.Result) (int, bool) {
	if v.Type != gjson.Number {
		return 0, false
	}
	n, err := strconv.Atoi(v.Raw)
	return n, err == nil && n >= 0
}

func (m *anthropicDeliveryMeter) delivered(data string) {
	if data == "" || data == "[DONE]" {
		return
	}
	e := gjson.Parse(data)
	switch e.Get("type").Str {
	case "message_start":
		m.base, m.haveBase = reportedCount(e.Get("message.usage.output_tokens"))
		m.proven, m.visible = 0, false
		m.unknown = len(e.Get("message.content").Array()) != 0
	case "content_block_start":
		b := e.Get("content_block")
		if b.Get("type").Str != "text" {
			m.unknown = true
		} else if b.Get("text").Str != "" {
			m.visible = true
		}
	case "content_block_delta":
		d := e.Get("delta")
		if d.Get("type").Str != "text_delta" {
			m.unknown = true
		} else if d.Get("text").Str != "" {
			m.visible = true
		}
	case "message_delta":
		if n, ok := reportedCount(e.Get("usage.output_tokens")); ok {
			if n < m.base {
				// Contradictory cumulative counters cannot establish a new charge.
				m.haveBase, m.proven, m.unknown = false, 0, true
				return
			}
			if m.haveBase && m.visible && !m.unknown {
				m.proven += n - m.base
			}
			m.base, m.haveBase, m.visible, m.unknown = n, true, false, false
		}
	case "content_block_stop", "ping", "message_stop":
	default:
		m.unknown = true
	}
}

func anthropicProviderFailed(data string) bool {
	switch gjson.Get(data, "error.type").Str {
	case "api_error", "server_error", "internal_server_error", "overloaded_error", "upstream_error", "rate_limit_error", "gateway_timeout", "timeout_error", "service_unavailable":
		return true
	default:
		return false
	}
}

func (m *anthropicDeliveryMeter) failure(usage *ClaudeUsage, data string) *failedDeliveryReceipt {
	u := gjson.Get(data, "usage")
	if n, ok := reportedCount(u.Get("input_tokens")); ok {
		usage.InputTokens = n
	}
	if n, ok := reportedCount(u.Get("output_tokens")); ok {
		usage.OutputTokens = n
		m.proven = min(m.proven, n)
	}
	return &failedDeliveryReceipt{outputTokens: m.proven}
}
