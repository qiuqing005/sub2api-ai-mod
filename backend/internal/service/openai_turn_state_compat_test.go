package service

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

func TestTurnStateHeaderRelayOnlyForCurrentResponse(t *testing.T) {
	svc := &OpenAIGatewayService{}
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	upstream := http.Header{}
	upstream.Set(openAICodexTurnStateHeader, "current-response-state")
	svc.relayOpenAICodexTurnState(c, &Account{ID: 1}, upstream)
	require.Equal(t, "current-response-state", c.Writer.Header().Get(openAICodexTurnStateHeader))

	svc.relayOpenAICodexTurnState(c, &Account{ID: 2}, http.Header{})
	require.Empty(t, c.Writer.Header().Get(openAICodexTurnStateHeader))
	var staged http.Header
	stageOpenAICodexTurnState(&staged, upstream)
	require.Equal(t, "current-response-state", extractOpenAICodexTurnState(staged))
	stageOpenAICodexTurnState(&staged, nil)
	require.Empty(t, extractOpenAICodexTurnState(staged))
}

func TestWSTurnStateUsesOnlyClientProtocolState(t *testing.T) {
	for _, mode := range []string{OpenAIWSIngressModeCtxPool, OpenAIWSIngressModePassthrough} {
		for _, supplied := range []bool{false, true} {
			for _, projected := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/client=%v/projected=%v", mode, supplied, projected), func(t *testing.T) {
					upstream := &openAIWSCaptureConn{events: [][]byte{codexWSCompletedEvent("resp_protocol")}}
					dialer := &codexWSStagedDialer{conns: []openAIWSClientConn{upstream}}
					cfg := codexWSWireProfileConfig()
					svc := codexWSWireProfileService(cfg)
					if mode == OpenAIWSIngressModePassthrough {
						svc.openaiWSPassthroughDialer = dialer
					} else {
						pool := newOpenAIWSConnPool(cfg)
						pool.setClientDialerForTest(dialer)
						svc.openaiWSPool = pool
					}
					account := wireProfileTestAccount(projected)
					account.Extra["openai_oauth_responses_websockets_v2_mode"] = mode
					inbound := codexWSIngressInbound()
					frame := codexWSTestFrame
					if supplied {
						inbound.Set(openAICodexTurnStateHeader, "client-state")
						var err error
						frame, err = sjson.Set(frame, "client_metadata."+openAICodexTurnStateHeader, "client-state")
						require.NoError(t, err)
					}
					runCodexWSIngress(t, svc, account, inbound, []string{frame})
					require.Len(t, dialer.Headers(), 1)
					require.Len(t, upstream.rawWrites, 1)
					state := gjson.GetBytes(upstream.rawWrites[0], "client_metadata."+openAICodexTurnStateHeader)
					if supplied {
						require.Equal(t, "client-state", state.String())
						if !projected {
							require.Equal(t, "client-state", dialer.Headers()[0].Get(openAICodexTurnStateHeader))
						}
					} else {
						require.Empty(t, dialer.Headers()[0].Get(openAICodexTurnStateHeader))
						require.False(t, state.Exists(), "must not synthesize retired ticket state")
					}
				})
			}
		}
	}
}
