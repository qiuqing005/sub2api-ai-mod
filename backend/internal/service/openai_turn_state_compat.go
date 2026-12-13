package service

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
)

// openAICodexTurnStateHeader is a standard client/upstream header. The
// removed ticket subsystem no longer harvests, injects, or validates it.
const openAICodexTurnStateHeader = "x-codex-turn-state"

func extractOpenAICodexTurnState(headers http.Header) string {
	if headers == nil {
		return ""
	}
	return strings.TrimSpace(headers.Get(openAICodexTurnStateHeader))
}

func stageOpenAICodexTurnState(dst *http.Header, upstream http.Header) {
	if dst == nil {
		return
	}
	dst.Del(http.CanonicalHeaderKey(openAICodexTurnStateHeader))
	if state := extractOpenAICodexTurnState(upstream); state != "" {
		if *dst == nil {
			*dst = http.Header{}
		}
		dst.Set(openAICodexTurnStateHeader, state)
	}
}

func (s *OpenAIGatewayService) relayOpenAICodexTurnState(c *gin.Context, account *Account, upstream http.Header) {
	if c == nil || c.Writer == nil {
		return
	}
	c.Writer.Header().Del(http.CanonicalHeaderKey(openAICodexTurnStateHeader))
	if state := extractOpenAICodexTurnState(upstream); state != "" {
		c.Writer.Header().Set(openAICodexTurnStateHeader, state)
	}
}
