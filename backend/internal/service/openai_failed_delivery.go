package service

import "github.com/tidwall/gjson"

func (r *OpenAIForwardResult) HasFailedDeliveryReceipt() bool {
	return r != nil && r.failedDelivery != nil
}

// A successful transport flush only confirms complete SSE frames, not a fragment
// of the current event. Successful requests never pay the tokenization cost.
type openAITextDelivery struct {
	written           deliveryTail
	complete, flushed int
}

func (d *openAITextDelivery) observe(data []byte, event string) {
	if event == "response.output_text.delta" && !d.written.full {
		if delta := gjson.GetBytes(data, "delta"); delta.Type == gjson.String {
			d.written.append(delta.Str)
		}
	}
}

func (d *openAITextDelivery) failed(model string, usage *OpenAIUsage, payload []byte) *failedDeliveryReceipt {
	if !openAIExplicitProviderFailure(payload) {
		return nil
	}
	return d.receipt(model, usage)
}

func (d *openAITextDelivery) receipt(model string, usage *OpenAIUsage) *failedDeliveryReceipt {
	n := d.written.countPrefix(model, d.flushed)
	if usage.OutputTokens > 0 {
		n = min(n, usage.OutputTokens)
	}
	return &failedDeliveryReceipt{outputTokens: n, localTokens: n}
}

// Called after an entire WS message is written, never for staged or dropped frames.
func (d *openAITextDelivery) websocketWrite(event string, data []byte) {
	d.observe(data, event)
	d.flushed = d.written.text.Len()
}

func (d *openAITextDelivery) finishWebSocketTurn(r *OpenAIForwardResult, providerFailed bool) {
	if providerFailed {
		r.failedDelivery = d.receipt(firstNonEmpty(r.UpstreamModel, r.Model), &r.Usage)
		if r.RequestID == "" {
			r.RequestID = openAIRawRelayWSTurnRequestID()
		}
	}
	*d = openAITextDelivery{}
}

// Use provider error fields, not prose or the HTTP status of the SSE transport.
func openAIExplicitProviderFailure(payload []byte) bool {
	for _, path := range []string{"response.error.code", "error.code", "code", "response.error.type", "error.type"} {
		code := gjson.GetBytes(payload, path).Str
		if code == "" {
			continue
		}
		switch code {
		case "server_error", "internal_server_error", "internal_error", "api_error", "upstream_error", "overloaded_error",
			"service_unavailable", "rate_limit_error", "rate_limit_exceeded", "gateway_timeout", "timeout_error":
			return true
		}
		// A specific rejection (for example content policy) takes precedence
		// over a generic error type in a compatible provider's envelope.
		return false
	}
	return false
}
