//go:build unit && goexperiment.jsonv2

package service

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestSegmentedCacheablePrefixForward(t *testing.T) {
	old := runtimeExtensions.Swap(nil)
	t.Cleanup(func() { runtimeExtensions.Store(old) })
	base := strings.Replace(string(segmentedTextFixture(segmentMinBytes)), "gpt-5.1", "gpt-6.3-astra", 1)
	for _, tc := range []struct {
		name, from, to string
		hit            bool
	}{
		{"astra", "", "", true},
		{"sol", "gpt-6.3-astra", "gpt-6.2-sol", true},
		{"mapped", "gpt-6.3-astra", "alias", true},
		{"scoped key", `"stream":true`, `"stream":true,"prompt_cache_key":"session-test"`, true},
		{"explicit store false", `"stream":true`, `"stream":true,"store":false,"instructions":""`, true},
		{"already developer", `"input":[`, `"input":[{"role":"developer","content":"existing"},`, false},
		{"starts assistant", `"role":"user"`, `"role":"assistant"`, false},
		{"system", `"input":[`, `"input":[{"role":"system","content":"mine"},`, false},
		{"configuration", `"input":[`, `"input":[{"type":"configuration_update","reasoning":{"effort":"high"}},`, false},
		{"continuation", `"stream":true`, `"stream":true,"previous_response_id":"resp_x"`, false},
		{"duplicate key", `"stream":true`, `"stream":true,"stream":true`, false},
		{"escaped separator", "aaaa", `\u2028`, false},
		{"oversized envelope", "", "", false},
		{"forced tier", "", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := []byte(strings.Replace(base, tc.from, tc.to, 1))
			if tc.name == "oversized envelope" {
				raw = bytes.Replace(raw, []byte(`"input":[`), []byte(`"input":[`+strings.Repeat(`{"role":"user","content":"`+strings.Repeat("s", 2048)+`"},`, 66)), 1)
			}
			original := bytes.Clone(raw)
			run := func(enabled bool, identity string) []byte {
				t.Helper()
				publishExtensionUpdates(map[string]string{extSegmentedJSON: strconv.FormatBool(enabled)})
				up := &segmentProbeUpstream{openAIResetRetryUpstream: &openAIResetRetryUpstream{
					responses: []*http.Response{
						openAIResetRetryStreamResponse("reset", &openAIStreamReadThenErrorCloser{reader: strings.NewReader(""), err: syscall.ECONNRESET}),
						openAIResetRetryStreamResponse("ok", io.NopCloser(strings.NewReader(openAIResetRetryCompletedStream))),
					},
				}}
				ctx := context.Background()
				if tc.name == "forced tier" {
					ctx = context.WithValue(ctx, ctxkey.Group, &Group{ID: 7, Platform: PlatformOpenAI, Status: StatusActive, Hydrated: true, ForceOpenAIFast: true})
				}
				c, _, _, svc := newOpenAIResetRetryForward(t, up, ctx)
				c.Request.Header.Set("session_id", "session-test")
				a := newOpenAIResetRetryAccount()
				a.Credentials["chatgpt_account_id"] = identity
				if tc.name == "mapped" {
					a.Credentials["model_mapping"] = map[string]any{"alias": "gpt-6.2-sol"}
				}
				commits := 0
				res, err := svc.ForwardWithStreamCommit(ctx, c, a, raw, func() { commits++ })
				require.NoError(t, err)
				require.Equal(t, 1, commits)
				require.Equal(t, 5, res.Usage.InputTokens)
				hit := tc.hit && enabled
				require.Equal(t, []bool{hit, hit}, up.segmented)
				require.Len(t, up.bodies, 2)
				require.True(t, bytes.Equal(up.bodies[0], up.bodies[1]))
				wire := up.bodies[0]
				if tc.name == "forced tier" {
					require.Equal(t, OpenAIFastTierPriority, gjson.GetBytes(wire, "service_tier").String())
				}
				if tc.name == "scoped key" {
					key := gjson.GetBytes(wire, "prompt_cache_key").String()
					require.NotEmpty(t, key)
					require.NotEqual(t, "session-test", key)
					require.Equal(t, up.requests[0].Header.Get("session_id"), up.requests[1].Header.Get("session_id"))
				}
				if hit {
					require.Equal(t, `""`, gjson.GetBytes(wire, "instructions").Raw)
					require.Equal(t, "developer", gjson.GetBytes(wire, "input.0.role").String())
					require.Equal(t, "user", gjson.GetBytes(wire, "input.1.role").String())
					require.Equal(t, int64(4), gjson.GetBytes(wire, "input.#").Int())
					model := gjson.GetBytes(wire, "model").String()
					require.Equal(t, defaultCodexSynthInstructions(model), gjson.GetBytes(wire, "input.0.content.0.text").String())
					require.Equal(t, "model="+model, up.requests[0].Header.Get(openAICodexRoutingHintHeader))
				}
				return wire
			}
			want, got := run(false, "first-account"), run(true, "first-account")
			require.True(t, bytes.Equal(want, got), "wire differs: %d vs %d", len(want), len(got))
			if tc.name == "scoped key" {
				other := run(true, "second-account")
				require.True(t, bytes.Equal(other, run(false, "second-account")))
				require.NotEqual(t, gjson.GetBytes(got, "prompt_cache_key").String(), gjson.GetBytes(other, "prompt_cache_key").String())
			}
			require.True(t, bytes.Equal(raw, original))
		})
	}
}

func TestSegmentedCacheablePrefixBorrowAndEscapes(t *testing.T) {
	for _, body := range []string{
		strings.Repeat(`null\"<>&\n\\`, 15000),
		strings.Repeat(`\u0000\/\u0026\u003c\\u00e9\u4e2d\ud83c\udf10`, 4300),
		strings.Repeat(`\\\/\n\"`, 30000),
		strings.Repeat("ab中", 25000) + `\u4e2d`,
	} {
		raw := []byte(`{"input":[{"role":"user","content":"` + body + `"},{"role":"assistant","content":[{"type":"output_text","text":"` + body + `"}]}],"model":"gpt-6.2-sol","stream":true,"store":false}`)
		tree, ok := decodeOpenAISegmentCandidate(raw, false)
		require.True(t, ok)
		require.True(t, applyCacheableCodexDefault(tree, "gpt-6.2-sol"))
		view := newOpenAIRequestView(raw)
		seg := view.segmentCacheableBody(tree)
		require.NotNil(t, seg)
		require.Len(t, seg.parts, 5)
		if !strings.Contains(body, `\u`) && !strings.Contains(body, `\/`) {
			require.Same(t, &raw[bytes.Index(raw, []byte(`"null`))], &seg.parts[1][0])
		}
		require.NoError(t, materializeHistoryText(tree))
		want, err := marshalOpenAIRequestBody(tree, segmentMinBytes)
		require.NoError(t, err)
		require.True(t, bytes.Equal(want, seg.bytes()))
		require.True(t, json.Valid(seg.bytes()))
	}
}

func TestSegmentedCacheablePrefixBudgetAndOutput(t *testing.T) {
	old := runtimeExtensions.Swap(nil)
	t.Cleanup(func() { runtimeExtensions.Store(old) })
	publishExtensionUpdates(map[string]string{extSegmentedJSON: "true"})
	raw := bytes.Replace(segmentedTextFixture(segmentMinBytes), []byte("gpt-5.1"), []byte("gpt-6.2-sol"), 1)
	up := &segmentProbeUpstream{openAIResetRetryUpstream: &openAIResetRetryUpstream{
		responses: []*http.Response{openAIResetRetryStreamResponse("partial", &openAIStreamReadThenErrorCloser{
			reader: strings.NewReader("data: {\"type\":\"response.output_text.delta\",\"delta\":\"visible\"}\n\n"), err: syscall.ECONNRESET,
		})},
	}}
	budget := httputil.NewBodyMemoryBudget(int64(len(raw) + 1))
	ctx, release := httputil.WithRequestBodyMemoryBudget(context.Background(), budget)
	c, _, _, svc := newOpenAIResetRetryForward(t, up, ctx)
	_, err := svc.Forward(ctx, c, newOpenAIResetRetryAccount(), raw)
	release()
	require.ErrorIs(t, err, httputil.ErrRequestBodyMemoryBudget)
	require.Empty(t, up.requests)
	_, used := budget.Snapshot()
	require.Zero(t, used)
	c, rec, _, svc := newOpenAIResetRetryForward(t, up, nil)
	_, err = svc.Forward(c.Request.Context(), c, newOpenAIResetRetryAccount(), raw)
	require.Error(t, err)
	require.Equal(t, []bool{true}, up.segmented)
	require.Contains(t, rec.Body.String(), "visible")
}
