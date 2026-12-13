package service

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestGPTImage26NativeCustomIdentity(t *testing.T) {
	previous := codexIdentityEnforcement.Load()
	t.Cleanup(func() { SetCodexIdentityEnforcementEnabled(previous) })
	customUA := "codex_cli_rs/0.150.0 (Windows 11.0.26100; x86_64)"
	for _, enabled := range []bool{false, true} {
		SetCodexIdentityEnforcementEnabled(enabled)
		req, err := newCodexDirectImagesRequest(context.Background(), "https://chatgpt.com/backend-api/codex/images/generations", []byte(`{}`), http.Header{}, customUA, true)
		require.NoError(t, err)
		identity := resolveCodexOutboundIdentity(customUA)
		require.Equal(t, identity.userAgent, req.Header.Get("User-Agent"))
		require.Equal(t, identity.originator, req.Header.Get("originator"))
		require.Equal(t, identity.version, req.Header.Get("version"))
		require.Equal(t, "text/event-stream", req.Header.Get("Accept"))
	}
}

func TestGPTImage26NativeWire(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		for _, mode := range []string{"device", "off", "session", "full"} {
			for _, tc := range []struct {
				name, endpoint string
				hasImage       bool
			}{
				{"text", openAIImagesGenerationsEndpoint, false},
				{"reference", openAIImagesGenerationsEndpoint, true},
				{"edit", openAIImagesEditsEndpoint, true},
			} {
				t.Run(fmt.Sprintf("%t/%s/%s", enabled, mode, tc.name), func(t *testing.T) {
					body := []byte(`{"model":"gpt-image-2.6-sunburst","prompt":"  draw a blue square  ","images":[{"image_url":"data:image/png;base64,AA=="}],"client_metadata":{"injected":true},"tools":[],"reasoning":{"effort":"high"}}`)
					if !tc.hasImage {
						body = []byte(`{"model":"gpt-image-2.6-sunburst","prompt":"  draw a blue square  ","client_metadata":{"injected":true},"tools":[],"reasoning":{"effort":"high"}}`)
					}
					c, _ := newOpenAIImagesTestContext(t, body)
					c.Request.URL.Path = tc.endpoint
					for _, key := range []string{"session-id", "session_id", "conversation_id", "x-codex-routing-hint", "x-codex-beta-features", "x-codex-turn-metadata", "x-codex-image-turn-id"} {
						c.Request.Header.Set(key, "untrusted-client-header")
					}
					up := &httpUpstreamRecorder{resp: openAIImagesJSONResponse()}
					svc := newOpenAIImagesTestService(up)
					account := wireProfileTestAccount(enabled)
					account.Extra[codexFingerprintModeExtraKey] = mode
					parsed, err := svc.ParseOpenAIImagesRequest(c, body)
					require.NoError(t, err)
					result, err := svc.ForwardImages(context.Background(), c, account, body, parsed, "")
					require.NoError(t, err)
					require.Equal(t, "gpt-image-2.6-sunburst", result.UpstreamModel)
					require.Equal(t, 1, result.ImageCount)
					wantFirst := "prompt"
					if tc.hasImage {
						wantFirst = "images"
					}
					require.Equal(t, tc.hasImage, gjson.GetBytes(up.lastBody, "images.0.image_url").Exists())
					require.Equal(t, wantFirst, topLevelKeys(t, up.lastBody)[0])
					require.Equal(t, "  draw a blue square  ", gjson.GetBytes(up.lastBody, "prompt").String())
					for _, key := range []string{"client_metadata", "reasoning", "tools", "instructions", "store", "prompt_cache_key"} {
						require.False(t, gjson.GetBytes(up.lastBody, key).Exists(), key)
					}
					require.ElementsMatch(t, []string{"authorization", "chatgpt-account-id", "accept", "content-type", "originator", "user-agent", "version", "x-codex-image-turn-id"}, codexProbeHeaderNames(up.lastReq.Header))
					require.Equal(t, "Bearer offline-token", up.lastReq.Header.Get("Authorization"))
					require.Equal(t, "offline-account", up.lastReq.Header.Get("ChatGPT-Account-ID"))
					_, err = uuid.Parse(up.lastReq.Header.Get("x-codex-image-turn-id"))
					require.NoError(t, err)
					require.Empty(t, up.lastReq.Header.Get("Content-Encoding"))
					require.Equal(t, int64(len(up.lastBody)), up.lastReq.ContentLength)
					replay, err := up.lastReq.GetBody()
					require.NoError(t, err)
					defer replay.Close()
					replayed, err := io.ReadAll(replay)
					require.NoError(t, err)
					require.Equal(t, up.lastBody, replayed)
				})
			}
		}
	}
}

func TestGPTImage26NativeAccountTest(t *testing.T) {
	up := &httpUpstreamRecorder{resp: openAIImagesJSONResponse()}
	svc := &AccountTestService{httpUpstream: up}
	c, rec := newOpenAIImagesTestContext(t, nil)
	err := svc.testOpenAIImageOAuth(c, context.Background(), directImagesTestAccount(), "gpt-image-2.6-sunburst", "draw a blue square")
	require.NoError(t, err)
	require.Equal(t, "/backend-api/codex/images/generations", up.lastReq.URL.Path)
	require.Contains(t, rec.Body.String(), `"type":"image"`)
	require.Contains(t, rec.Body.String(), `"success":true`)
	require.NotEmpty(t, up.lastReq.Header.Get("x-codex-image-turn-id"))
	require.Empty(t, up.lastReq.Header.Get("OpenAI-Beta"))
}

func TestGPTImage26NativeShadowAndMapping(t *testing.T) {
	parent := directImagesTestAccount()
	parent.Status = StatusActive
	shadow := &Account{ID: 99, ParentAccountID: &parent.ID, Platform: PlatformOpenAI, Type: AccountTypeOAuth,
		Credentials: map[string]any{"model_mapping": map[string]any{"gpt-image-2": "gpt-image-2.6-flare"}}}
	body := []byte(`{"model":"gpt-image-1","prompt":"draw"}`)
	c, _ := newOpenAIImagesTestContext(t, body)
	up := &httpUpstreamRecorder{resp: openAIImagesJSONResponse()}
	svc := newOpenAIImagesTestService(up)
	svc.accountRepo = newStubCredRepo(parent)
	parsed, err := svc.ParseOpenAIImagesRequest(c, body)
	require.NoError(t, err)
	result, err := svc.ForwardImages(context.Background(), c, shadow, body, parsed, "gpt-image-2")
	require.NoError(t, err)
	require.Equal(t, "gpt-image-2.6-flare", result.UpstreamModel)
	require.Equal(t, "Bearer test-token", up.lastReq.Header.Get("Authorization"))
	require.Equal(t, "test-account", up.lastReq.Header.Get("ChatGPT-Account-ID"))
	require.Equal(t, "/backend-api/codex/images/generations", up.lastReq.URL.Path)
}
