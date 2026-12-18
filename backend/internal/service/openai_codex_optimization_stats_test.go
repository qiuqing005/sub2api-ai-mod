//go:build unit

package service

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func codexTestBucket(size int) CodexOptimizationBucket {
	buckets := SnapshotCodexOptimizations().Buckets
	for i := len(buckets) - 1; i >= 0; i-- {
		if buckets[i].MinBytes <= int64(size) {
			return buckets[i]
		}
	}
	panic("missing size bucket")
}

func TestCodexOptimizationSnapshot(t *testing.T) {
	old := runtimeExtensions.Swap(nil)
	defer runtimeExtensions.Store(old)
	body := codexCompressionTestBody()
	before := codexTestBucket(len(body)).Compression
	a := codexCompressionEnabledAccount()
	for _, tc := range []string{"disabled", "one_shot", "read", "hit"} {
		r := newCodexUpstreamTestRequest(t, chatgptCodexURL, body)
		account := a
		switch tc {
		case "disabled":
			account = newOpenAIResetRetryAccount()
		case "one_shot":
			r.GetBody = nil
		case "read":
			r.GetBody = func() (io.ReadCloser, error) { return nil, errors.New("test private data") }
		}
		err := applyCodexRequestCompression(r, account)
		require.Equal(t, tc == "read", err != nil)
		require.NoError(t, r.Body.Close())
		if tc == "hit" {
			require.NoError(t, applyCodexRequestCompression(r, a))
			require.Equal(t, int64(len(body))-r.ContentLength, codexTestBucket(len(body)).Compression.SavedBytes-before.SavedBytes)
		}
	}
	m := codexTestBucket(len(body)).Compression
	require.EqualValues(t, 4, m.Seen-before.Seen)
	require.EqualValues(t, 2, m.Applicable-before.Applicable)
	require.EqualValues(t, 1, m.Hits-before.Hits)
	require.EqualValues(t, 1, m.Disabled-before.Disabled)
	require.EqualValues(t, 1, m.Ineligible-before.Ineligible)
	require.EqualValues(t, 1, m.Failures-before.Failures)
	require.Equal(t, m.Applicable, m.Hits+m.Fallbacks+m.Failures)
	require.Equal(t, m.Seen, m.Applicable+m.Disabled+m.Ineligible)
	require.EqualValues(t, len(body), m.InputBytes-before.InputBytes)
	require.Greater(t, m.ElapsedNS, before.ElapsedNS)
	require.NotContains(t, m.Reasons, "test private data")
	m.Reasons["not_shared"] = 42
	require.NotContains(t, codexTestBucket(len(body)).Compression.Reasons, "not_shared")
}

func TestCodexOptimizationIngressAndSegment(t *testing.T) {
	old := runtimeExtensions.Swap(nil)
	defer runtimeExtensions.Store(old)
	body := segmentedTextFixture(segmentMinBytes)
	before := codexTestBucket(len(body))
	require.False(t, ParseOpenAIResponsesIngress(body).escapes)
	publishExtensionUpdates(map[string]string{extRustCore: "true", extSegmentedJSON: "true"})
	fields := ParseOpenAIResponsesIngress(body)
	require.False(t, fields.escapes)
	escaped := bytes.Replace(body, []byte("aaaaaa"), []byte(`\u0061`), 1)
	require.True(t, ParseOpenAIResponsesIngress(escaped).escapes)
	up := &openAIResetRetryUpstream{responses: []*http.Response{
		openAIResetRetryStreamResponse("ok", io.NopCloser(strings.NewReader(openAIResetRetryCompletedStream))),
	}}
	c, _, _, svc := newOpenAIResetRetryForward(t, up, nil)
	_, err := svc.ForwardWithIngress(c.Request.Context(), c, newOpenAIResetRetryAccount(), body, nil, &fields)
	require.NoError(t, err)
	after := codexTestBucket(len(body))
	require.EqualValues(t, 3, after.RustScan.Seen-before.RustScan.Seen)
	require.EqualValues(t, 1, after.RustScan.Disabled-before.RustScan.Disabled)
	require.EqualValues(t, 2, after.RustScan.Applicable-before.RustScan.Applicable)
	if nativeCoreReady {
		require.EqualValues(t, 1, after.RustScan.Hits-before.RustScan.Hits)
		require.EqualValues(t, 1, after.RustScan.Reasons["needs_go_scan"]-before.RustScan.Reasons["needs_go_scan"])
	} else {
		require.EqualValues(t, 2, after.RustScan.Reasons["unavailable"]-before.RustScan.Reasons["unavailable"])
	}
	require.EqualValues(t, 1, after.Segment.Seen-before.Segment.Seen)
	if segmentCodecAvailable {
		require.EqualValues(t, 1, after.Segment.Hits-before.Segment.Hits)
		require.GreaterOrEqual(t, after.Segment.SavedBytes-before.Segment.SavedBytes, int64(segmentMinBytes))
	} else {
		require.EqualValues(t, 1, after.Segment.Reasons["codec_unavailable"]-before.Segment.Reasons["codec_unavailable"])
	}
}

func TestCodexOptimizationSizeBoundaries(t *testing.T) {
	for _, limit := range []int{nativeJSONMin, largeOpenAIRequestBytes, segmentMinBytes, segmentZstdWindow, 32 << 20, 64 << 20} {
		require.Less(t, codexTestBucket(limit-1).MinBytes, int64(limit))
		require.Equal(t, int64(limit), codexTestBucket(limit).MinBytes)
	}
	require.WithinDuration(t, time.Now(), SnapshotCodexOptimizations().SampledAt, time.Second)
}

func TestCodexIngressScanReasons(t *testing.T) {
	old := runtimeExtensions.Swap(nil)
	defer runtimeExtensions.Store(old)
	publishExtensionUpdates(map[string]string{extRustCore: "true"})
	for _, tc := range []struct {
		name, value          string
		needsGo, hidesLetter bool
	}{
		{"utf8", "中文", false, false},
		{"line_break", `\n`, false, false},
		{"unicode_escape", `\u4e2d`, true, false},
		{"literal_slash", `C:\\users`, true, false},
		{"terminal_color", `\u001b[32m`, true, false},
		{"html_safe", `\u003c`, true, false},
		{"ascii_escape", `\u0061`, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := []byte(`{"input":"` + strings.Repeat("x", nativeJSONMin) + tc.value + `"}`)
			before := codexTestBucket(len(body)).RustScan
			escaped, hit := codexIngressMayEscape(body)
			after := codexTestBucket(len(body)).RustScan
			require.Equal(t, tc.hidesLetter, escaped)
			require.Equal(t, nativeCoreReady && !tc.needsGo, hit)
			require.EqualValues(t, 0, after.Failures-before.Failures)
			if !nativeCoreReady {
				require.EqualValues(t, 1, after.Reasons["unavailable"]-before.Reasons["unavailable"])
			} else if tc.needsGo {
				require.EqualValues(t, 1, after.Reasons["needs_go_scan"]-before.Reasons["needs_go_scan"])
			} else {
				require.EqualValues(t, 1, after.Hits-before.Hits)
			}
		})
	}
}
