//go:build capacityprobe

package service

import (
	"context"
	"net/http"
)

// PrepareCodexCapacityProbeRequest exposes the production request identity
// pipeline only to the explicitly tagged, temporary capacity probe binary.
func PrepareCodexCapacityProbeRequest(
	account *Account,
	clientHeaders http.Header,
	requestHeaders http.Header,
	body map[string]any,
	model string,
) (string, string) {
	upstreamModel := normalizeOpenAIModelForUpstream(account, model)
	body["model"] = upstreamModel
	ids := resolveCodexFingerprintIDsFromRequest(account, clientHeaders)
	applyCodexFingerprintHeaders(requestHeaders, ids)
	applyCodexFingerprintClientMetadata(body, ids)
	ensureCodexIdentityHeaders(requestHeaders)
	setOpenAIChatGPTAccountHeaders(requestHeaders, account)
	enforceCodexIdentityHeadersWithUA(requestHeaders, account.GetOpenAIUserAgent())
	setOpenAICodexRoutingHint(requestHeaders, account, upstreamModel, "")
	account.ApplyHeaderOverrides(context.Background(), requestHeaders)
	return chatgptCodexAPIURL, upstreamModel
}
