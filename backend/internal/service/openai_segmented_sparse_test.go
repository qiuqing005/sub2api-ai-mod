//go:build unit && goexperiment.jsonv2

package service

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestSegmentedRustHistoryObservation(t *testing.T) {
	old := runtimeExtensions.Swap(nil)
	defer runtimeExtensions.Store(old)
	publishExtensionUpdates(map[string]string{extRustCore: "true"})
	before := codexTestBucket(segmentZstdWindow).RustDecode
	var dst []byte
	for _, suffix := range []string{`\/\n\\`, `\u4e2d\ud83c\udf10`, `\uZZZZ`} {
		q := []byte(`"` + strings.Repeat("x", nativeJSONMin) + suffix + `"`)
		want, err := jsontext.AppendUnquote(nil, q)
		got, actual := unquoteCodexHistory(dst, q, segmentZstdWindow)
		require.Equal(t, err == nil, actual == nil)
		if err == nil {
			require.True(t, bytes.Equal(want, got))
			dst = got
		}
	}
	after := codexTestBucket(segmentZstdWindow).RustDecode
	require.EqualValues(t, 3, after.Applicable-before.Applicable)
	if nativeCoreReady {
		require.EqualValues(t, 1, after.Hits-before.Hits)
		require.EqualValues(t, 2, after.Fallbacks-before.Fallbacks)
	} else {
		require.EqualValues(t, 3, after.Reasons["unavailable"]-before.Reasons["unavailable"])
	}
}

func TestSegmentedSparseToolWire(t *testing.T) {
	old := runtimeExtensions.Swap(nil)
	t.Cleanup(func() { runtimeExtensions.Store(old) })
	const block = 64 << 10
	const arguments = `{\"line\":9007199254740993,\"file\":\"C:\\\\src\\u4e2d\",\"value\":\"\uD83C\uDF10\"}`
	output := strings.Repeat("x", block-1) + "中" + strings.Repeat("y", block-4) +
		`\uD83C\uDF10\\u0041\\\/\u0000\u0008\u000a\u003c\/\u4e2d` +
		strings.Repeat("z", segmentZstdWindow)
	base := strings.Replace(toolSegmentFixture(0), "gpt-5.1", "gpt-6.3-astra", 1)
	base = strings.Replace(base, `{\"line\":1}`, arguments, 1)
	start := strings.LastIndex(base, `"output":"`) + len(`"output":"`)
	raw := []byte(base[:start] + output + base[strings.LastIndex(base, `","call_id":"fc_b"`):])
	original := bytes.Clone(raw)
	tree, ok := decodeOpenAISegmentCandidate(raw, true)
	require.True(t, ok)
	require.True(t, applyCacheableCodexDefault(tree, "gpt-6.3-astra"))
	view := newOpenAIRequestView(raw)
	seg := view.segmentCacheableBody(tree)
	require.NotNil(t, seg)
	require.Positive(t, seg.sparseEdits)
	require.Less(t, seg.owned, segmentMaxEnvelope)
	last := seg.parts[len(seg.parts)-2]
	require.Greater(t, len(last), segmentZstdWindow)
	require.Same(t, &raw[start+len(output)-segmentZstdWindow], &last[len(last)-segmentZstdWindow-1])
	require.NoError(t, materializeHistoryText(tree))
	want, err := marshalOpenAIRequestBody(tree, len(raw))
	require.NoError(t, err)
	require.True(t, bytes.Equal(want, seg.bytes()))

	run := func(enabled bool) []byte {
		t.Helper()
		flag := "false"
		if enabled {
			flag = "true"
		}
		publishExtensionUpdates(map[string]string{extToolMemory: flag, extSegmentedZstd: flag})
		up := &segmentProbeUpstream{openAIResetRetryUpstream: &openAIResetRetryUpstream{
			responses: []*http.Response{openAIResetRetryStreamResponse("ok", io.NopCloser(strings.NewReader(openAIResetRetryCompletedStream)))},
		}}
		c, _, _, svc := newOpenAIResetRetryForward(t, up, nil)
		MarkOpenAIRequestBodyJSONValidated(c)
		fields := ParseOpenAIResponsesIngress(raw)
		account := newOpenAIResetRetryAccount()
		account.Extra = map[string]any{"codex_request_compression": true}
		_, err := svc.ForwardWithIngress(c.Request.Context(), c, account, raw, nil, &fields)
		require.NoError(t, err)
		require.Equal(t, []bool{enabled}, up.segmented)
		require.Equal(t, "zstd", up.requests[0].Header.Get("Content-Encoding"))
		return decodeZstd(t, up.bodies[0])
	}
	compat, got := run(false), run(true)
	require.True(t, bytes.Equal(compat, got))
	require.Equal(t, gjson.GetBytes(raw, "input.1.arguments").String(), gjson.GetBytes(got, "input.2.arguments").String())
	require.True(t, bytes.Equal(original, raw))
}

func TestSegmentedSparseEscapesAndJoins(t *testing.T) {
	for _, value := range []string{
		`\u003ctodo\u002dguard\u003e`,
		`<sub2api-\u0063\u006caude-code-todo-guard>`,
		`\\u003ctodo-guard>`,
		strings.Repeat(`\u0061`, maxSparseHistoryEdits+1),
	} {
		var b segmentedOpenAIBody
		q := []byte(`"` + strings.Repeat("a", segmentMaxEnvelope) + value + `"`)
		require.NoError(t, b.appendHistoryWire(context.Background(), borrowedHistoryText{quoted: q}))
		want := bytes.Contains(b.bytes(), []byte(openAICompatClaudeCodeTodoGuardMarker)) ||
			bytes.Contains(b.bytes(), []byte(openAICompatClaudeCodeTodoGuardLegacyMarker))
		require.Equal(t, want, b.hasBridgeMarker())
		require.LessOrEqual(t, len(b.parts), 2*maxSparseHistoryEdits+1)
		if strings.HasPrefix(value, `\u0061`) {
			require.Zero(t, b.sparseEdits)
		}
	}
}
