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

type segmentBudgetUpstream struct {
	*segmentProbeUpstream
	budget *httputil.BodyMemoryBudget
	used   int64
}

func (u *segmentBudgetUpstream) Do(req *http.Request, proxy string, id int64, concurrency int) (*http.Response, error) {
	_, u.used = u.budget.Snapshot()
	return u.segmentProbeUpstream.Do(req, proxy, id, concurrency)
}

func TestSegmentedFallbackBudgetLifetime(t *testing.T) {
	old := runtimeExtensions.Swap(nil)
	t.Cleanup(func() { runtimeExtensions.Store(old) })
	const parent = 123
	run := func(t *testing.T, raw []byte, enabled bool, limit int64, reject bool) ([]byte, int64) {
		t.Helper()
		publishExtensionUpdates(map[string]string{extSegmentedJSON: strconv.FormatBool(enabled)})
		budget := httputil.NewBodyMemoryBudget(limit + parent)
		ctx, release := httputil.WithRequestBodyMemoryBudget(context.Background(), budget)
		defer release()
		require.NoError(t, httputil.ReserveRequestBodyMemory(ctx, parent))
		up := &segmentBudgetUpstream{budget: budget, segmentProbeUpstream: &segmentProbeUpstream{
			openAIResetRetryUpstream: &openAIResetRetryUpstream{
				responses: []*http.Response{openAIResetRetryStreamResponse("ok", io.NopCloser(strings.NewReader(openAIResetRetryCompletedStream)))},
			},
		}}
		c, rec, _, svc := newOpenAIResetRetryForward(t, up, ctx)
		_, err := svc.Forward(ctx, c, newOpenAIResetRetryAccount(), raw)
		_, used := budget.Snapshot()
		require.EqualValues(t, parent, used)
		if reject {
			require.ErrorIs(t, err, httputil.ErrRequestBodyMemoryBudget)
			require.Empty(t, up.requests)
			require.Zero(t, rec.Body.Len())
			return nil, 0
		}
		require.NoError(t, err)
		require.Equal(t, []bool{false}, up.segmented)
		return up.bodies[0], up.used - parent
	}
	text := strings.Repeat("a", segmentMinBytes) + `\n\u2028`
	for _, tc := range []struct {
		name, role, extra string
	}{
		{"late escape", "user", ""},
		{"assistant first", "assistant", ""},
		{"shape miss", "user", `,"metadata":{"flag":true}`},
		{"duplicate key", "user", `,"role":"user"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := []byte(`{"model":"gpt-6.2-sol","stream":true,"input":[{"role":"` + tc.role + `","content":"` + text + `"` + tc.extra + `}]}`)
			want, _ := run(t, raw, false, 8<<20, false)
			peak := int64(len(text) + 2 + len(want))
			run(t, raw, true, int64(len(text)+1), true)
			run(t, raw, true, peak-1, true)
			got, held := run(t, raw, true, peak, false)
			require.True(t, bytes.Equal(want, got))
			require.EqualValues(t, len(want), held, "only the encoded body survives to upload")
		})
	}
}

func TestSegmentedFallbackRejectBeforeExpansion(t *testing.T) {
	quoted := []byte(`"` + strings.Repeat(`\u0061`, 1024) + `"`)
	for _, field := range []string{"content", "output", "text"} {
		t.Run(field, func(t *testing.T) {
			value := map[string]any{field: borrowedHistoryText{quoted: quoted}}
			item := value
			if field == "text" {
				item = map[string]any{"content": []any{value}}
			}
			tree := map[string]any{"input": []any{item}}
			budget := httputil.NewBodyMemoryBudget(int64(len(quoted) - 1))
			ctx, release := httputil.WithRequestBodyMemoryBudget(context.Background(), budget)
			defer release()
			out, err := marshalSegmentFallback(ctx, tree, len(quoted))
			require.ErrorIs(t, err, httputil.ErrRequestBodyMemoryBudget)
			require.Nil(t, out)
			require.IsType(t, borrowedHistoryText{}, value[field])
			_, held := budget.Snapshot()
			require.Zero(t, held)
		})
	}
}

func TestSegmentedFallbackExactOutput(t *testing.T) {
	for _, text := range []string{
		"short after compaction",
		strings.Repeat("a", 4095) + "中" + strings.Repeat("\u2028\u2029<&>\n\x00\"\\", 160000),
	} {
		tree := map[string]any{"input": []any{map[string]any{"content": text}}, "n": json.Number("1.50e+34")}
		if len(text) > 4096 {
			tree["more"] = []any{strings.Repeat("x", 3000), strings.Repeat("y", 3000), strings.Repeat("a\\\n", 3000)}
		}
		want, err := marshalOpenAIRequestBody(tree, segmentMinBytes)
		require.NoError(t, err)
		for _, limit := range []int{len(want) - 1, len(want)} {
			budget := httputil.NewBodyMemoryBudget(int64(limit))
			ctx, release := httputil.WithRequestBodyMemoryBudget(context.Background(), budget)
			got, err := marshalSegmentFallback(ctx, tree, segmentMinBytes)
			_, held := budget.Snapshot()
			release()
			if limit < len(want) {
				require.ErrorIs(t, err, httputil.ErrRequestBodyMemoryBudget)
				require.Nil(t, got)
				require.Zero(t, held)
				continue
			}
			require.NoError(t, err)
			require.True(t, bytes.Equal(want, got))
			require.EqualValues(t, len(want), cap(got))
			require.EqualValues(t, cap(got), held)
		}
	}
}

func TestSegmentedFallbackEncodeErrorReleasesHistory(t *testing.T) {
	quoted := []byte(`"` + strings.Repeat(`\n`, 4096) + `"`)
	tree := map[string]any{"input": []any{map[string]any{"content": borrowedHistoryText{quoted: quoted}}}, "n": json.Number("bad")}
	budget := httputil.NewBodyMemoryBudget(int64(len(quoted)))
	ctx, release := httputil.WithRequestBodyMemoryBudget(context.Background(), budget)
	defer release()
	out, err := marshalSegmentFallback(ctx, tree, len(quoted))
	require.Error(t, err)
	require.NotErrorIs(t, err, httputil.ErrRequestBodyMemoryBudget)
	require.Nil(t, out)
	_, held := budget.Snapshot()
	require.Zero(t, held)
}

func TestSegmentedFallbackCompatibilityBudget(t *testing.T) {
	text := strings.Repeat("a", 4096) + `\ud800\n` + strings.Repeat("\xff", 32)
	raw := []byte(`{"input":[{"role":"user","content":"` + text + `"}]}`)
	want, err := decodeOpenAIHTTPHistory(raw)
	require.NoError(t, err)
	capacity := len(text) + 2 + 2*32
	for _, limit := range []int{capacity - 1, capacity} {
		budget := httputil.NewBodyMemoryBudget(int64(limit))
		ctx, release := httputil.WithRequestBodyMemoryBudget(context.Background(), budget)
		got, err := decodeOpenAIHistoryFields(ctx, raw, false, false)
		_, held := budget.Snapshot()
		release()
		if limit < capacity {
			require.ErrorIs(t, err, httputil.ErrRequestBodyMemoryBudget)
			require.Zero(t, held)
			continue
		}
		require.NoError(t, err)
		require.Equal(t, want, got)
		require.EqualValues(t, capacity, held)
	}
}

func TestSegmentedDenseWireBudget(t *testing.T) {
	q := []byte(`"` + strings.Repeat(`\u0061`, segmentMaxEnvelope/6+1) + `"`)
	for _, limit := range []int{len(q) - 1, len(q)} {
		budget := httputil.NewBodyMemoryBudget(int64(limit))
		ctx, release := httputil.WithRequestBodyMemoryBudget(context.Background(), budget)
		var b segmentedOpenAIBody
		err := b.appendHistoryWire(ctx, borrowedHistoryText{quoted: q})
		_, held := budget.Snapshot()
		release()
		if limit < len(q) {
			require.ErrorIs(t, err, httputil.ErrRequestBodyMemoryBudget)
			require.Empty(t, b.parts)
			require.Zero(t, held)
			continue
		}
		require.NoError(t, err)
		require.Len(t, b.parts, 1)
		require.EqualValues(t, cap(b.parts[0]), held)
		require.Greater(t, held, b.size())
	}
}

func TestSegmentedFallbackToolArguments(t *testing.T) {
	args := `{\"path\":\"` + strings.Repeat("a", segmentMaxEnvelope) + `\"}`
	raw := []byte(`{"model":"gpt-6.2-sol","stream":true,"input":[{"role":"user","content":"` + strings.Repeat("x", 8192) +
		`"},{"type":"function_call","name":"run","arguments":"` + args + `","call_id":"fc_x"},` +
		`{"type":"function_call_output","call_id":"fc_x","output":"ok"}]}`)
	want, err := decodeOpenAIHTTPHistory(raw)
	require.NoError(t, err)
	require.True(t, applyCacheableCodexDefault(want, "gpt-6.2-sol"))
	wire, err := marshalOpenAIRequestBody(want, len(raw))
	require.NoError(t, err)
	budget := httputil.NewBodyMemoryBudget(int64(len(args) + 2 + len(wire)))
	ctx, release := httputil.WithRequestBodyMemoryBudget(context.Background(), budget)
	defer release()
	history, drop := httputil.WithRequestBodyMemoryScope(ctx)
	defer drop()
	tree, eligible, err := prepareOpenAISegmentCandidate(history, raw, true, true)
	require.NoError(t, err)
	require.True(t, eligible)
	require.True(t, applyCacheableCodexDefault(tree, "gpt-6.2-sol"))
	view := newOpenAIRequestView(raw)
	seg, err := view.segmentCacheableBodyWithBudget(ctx, tree)
	require.NoError(t, err)
	require.Nil(t, seg)
	got, err := marshalSegmentFallback(ctx, tree, len(raw))
	require.NoError(t, err)
	require.True(t, bytes.Equal(wire, got))
	_, held := budget.Snapshot()
	require.EqualValues(t, len(args)+2+len(wire), held)
	drop()
	_, held = budget.Snapshot()
	require.EqualValues(t, len(wire), held)
}

func TestSegmentedFallbackPatchBudget(t *testing.T) {
	raw := []byte(`  {"model":"old","stream":true,"input":[]} `)
	for _, patches := range [][]openAIRequestPatch{
		{{path: "store", value: false}},
		{{path: "model", value: "mapped"}, {path: "instructions", value: "line\n<>&"}},
	} {
		want, err := applyOpenAIRequestPatchesSequential(raw, patches)
		require.NoError(t, err)
		view := requestViewWithPatches(raw, patches)
		for _, limit := range []int{len(want) - 1, len(want)} {
			budget := httputil.NewBodyMemoryBudget(int64(limit))
			ctx, release := httputil.WithRequestBodyMemoryBudget(context.Background(), budget)
			got, err := view.applySegmentPatches(ctx)
			_, held := budget.Snapshot()
			release()
			if limit < len(want) {
				require.ErrorIs(t, err, httputil.ErrRequestBodyMemoryBudget)
				require.Nil(t, got)
				require.Zero(t, held)
				continue
			}
			require.NoError(t, err)
			require.Equal(t, want, got)
			require.EqualValues(t, cap(got), held)
		}
	}
}
