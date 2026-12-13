package service

import (
	"bytes"
	"fmt"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/gin-gonic/gin"
)

// mergeResponsesClientToolMappings keeps the reversible information collected
// at each request-rewrite stage. A later rewrite must not discard tools that
// were lowered earlier in the same request.
func mergeResponsesClientToolMappings(
	base apicompat.ResponsesClientToolMapping,
	extra apicompat.ResponsesClientToolMapping,
) apicompat.ResponsesClientToolMapping {
	merged := apicompat.ResponsesClientToolMapping{
		ToolSearch: base.ToolSearch || extra.ToolSearch,
	}
	if len(base.CustomTools) > 0 || len(extra.CustomTools) > 0 {
		merged.CustomTools = make(map[string]bool, len(base.CustomTools)+len(extra.CustomTools))
		for name, present := range base.CustomTools {
			merged.CustomTools[name] = present
		}
		for name, present := range extra.CustomTools {
			merged.CustomTools[name] = present
		}
	}
	if len(base.NamespaceTools) > 0 || len(extra.NamespaceTools) > 0 {
		merged.NamespaceTools = make(map[string]apicompat.ResponsesNamespaceName, len(base.NamespaceTools)+len(extra.NamespaceTools))
		for name, identity := range base.NamespaceTools {
			merged.NamespaceTools[name] = identity
		}
		for name, identity := range extra.NamespaceTools {
			merged.NamespaceTools[name] = identity
		}
	}
	if len(base.LocalShellTools) > 0 || len(extra.LocalShellTools) > 0 {
		merged.LocalShellTools = make(map[string]bool, len(base.LocalShellTools)+len(extra.LocalShellTools))
		for name, present := range base.LocalShellTools {
			merged.LocalShellTools[name] = present
		}
		for name, present := range extra.LocalShellTools {
			merged.LocalShellTools[name] = present
		}
	}
	return merged
}

// finalizeGrokResponsesBodyForUpstream is the last request-body compatibility
// gate before an xAI Responses HTTP request is created. Several Grok routes
// add cache/search tools after the initial request adaptation, so early
// sanitization alone is not sufficient.
func finalizeGrokResponsesBodyForUpstream(
	c *gin.Context,
	body []byte,
) ([]byte, error) {
	var err error
	body, err = sanitizeGrokResponsesInput(body)
	if err != nil {
		return nil, fmt.Errorf("sanitize Grok Responses input at egress: %w", err)
	}

	if needsOpenAIResponsesClientToolAdaptation(body) {
		inherited, _ := grokResponsesClientToolMapping(c)
		adapted, discovered, adaptErr := adaptResponsesClientToolsForFunctionUpstreamWithMapping(
			body,
			"Grok",
			inherited,
		)
		if adaptErr != nil {
			return nil, fmt.Errorf("adapt Grok Responses client tools at egress: %w", adaptErr)
		}
		body = adapted
		merged := mergeResponsesClientToolMappings(inherited, discovered)
		if hasGrokResponsesClientToolMapping(merged) {
			setGrokResponsesClientToolMapping(c, merged)
		}
	}

	body, err = sanitizeGrokUnsupportedFields(body)
	if err != nil {
		return nil, fmt.Errorf("sanitize Grok unsupported fields at egress: %w", err)
	}
	body, err = sanitizeGrokResponsesTools(body)
	if err != nil {
		return nil, fmt.Errorf("sanitize Grok Responses tools at egress: %w", err)
	}
	return body, nil
}

// finalizeOpenAIResponsesBodyForFunctionUpstream applies the same last-mile
// adaptation to OpenAI API-key and OpenCode Go Responses passthrough routes.
// The caller decides whether this route is eligible for function-only tool
// lowering; this helper only performs the rewrite and preserves its mapping.
func finalizeOpenAIResponsesBodyForFunctionUpstream(
	c *gin.Context,
	account *Account,
	body []byte,
	compactPath bool,
) ([]byte, error) {
	if !shouldAdaptOpenAIResponsesClientToolsForPassthrough(account, body, compactPath) {
		return body, nil
	}

	inherited, _ := openAIResponsesClientToolMapping(c)
	upstreamName := "OpenAI"
	if account != nil && account.IsOpenCodeGo() {
		upstreamName = "OpenCode Go"
	}
	// Keep support for the newer input[].additional_tools carrier in this
	// last-mile path as well. The ordinary adapter promotes that carrier before
	// lowering tools, while the inherited-mapping adapter intentionally operates
	// on an already normalized request.
	adapted, discovered, err := adaptOpenAIResponsesClientTools(body)
	if err != nil {
		return nil, fmt.Errorf("adapt %s Responses client tools at egress: %w", upstreamName, err)
	}
	hasInheritedMapping := hasOpenAIResponsesClientToolMapping(inherited)
	if bytes.Equal(adapted, body) && hasInheritedMapping {
		adapted, discovered, err = adaptResponsesClientToolsForFunctionUpstreamWithMapping(
			body,
			upstreamName,
			inherited,
		)
		if err != nil {
			return nil, fmt.Errorf("adapt inherited %s Responses client tools at egress: %w", upstreamName, err)
		}
	}
	merged := mergeResponsesClientToolMappings(inherited, discovered)
	if hasOpenAIResponsesClientToolMapping(merged) {
		setOpenAIResponsesClientToolMapping(c, merged)
	}
	return adapted, nil
}
