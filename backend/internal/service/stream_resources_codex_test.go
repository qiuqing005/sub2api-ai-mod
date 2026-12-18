//go:build unit

package service

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
	"github.com/stretchr/testify/require"
)

func TestCodexResourcePressureAndRecovery(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		high, middle         [3]float64
		fast, compact, reuse bool
	}{
		{"fast", [3]float64{85, 20, 1}, [3]float64{71, 20, 1}, true, false, true},
		{"compact", [3]float64{10, 80, 1}, [3]float64{10, 71, 1}, false, true, false},
		{"io_guard", [3]float64{10, 20, 10}, [3]float64{10, 20, 4}, false, false, true},
		{"fast_compact", [3]float64{90, 90, 11}, [3]float64{78, 73, 6}, true, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var h codexPressureHistory
			var p streamPressure
			now := time.Now()
			step := func(v [3]float64) codexCompressionPolicy {
				now = now.Add(streamSampleInterval)
				p = p.update(now, v[0], v[1], v[2])
				return h.observe(p, false)
			}
			normal := step([3]float64{30, 40, 2})
			want := codexCompressionPolicy{fast: tc.fast, compact: tc.compact, reuse: tc.reuse}
			require.Equal(t, want, step(tc.high))
			require.Equal(t, want, step(tc.middle))
			require.Equal(t, tc.name, h.Strategy)
			require.False(t, h.observe(p, true).fast)
			require.Equal(t, tc.compact, want.capacity(1<<20) == 64<<10)
			require.Equal(t, normal, step([3]float64{69, 69, 3}))
			require.Equal(t, "balanced", h.Strategy)
			require.EqualValues(t, 2, h.Switches)
			require.EqualValues(t, 1, h.Recoveries)
			step(tc.high)
			step([3]float64{-1, -1, -1})
			require.EqualValues(t, 1, h.Recoveries)
			step(tc.high)
			now = now.Add(streamSampleMaxAge)
			step([3]float64{-1, -1, -1})
			require.EqualValues(t, 1, h.Recoveries)
		})
	}
}

func TestCodexPressurePreservesFrames(t *testing.T) {
	original := runtimeExtensions.Swap(nil)
	defer runtimeExtensions.Store(original)
	last := auditResources.last.Load()
	defer auditResources.last.Store(last)
	body := segmentedTextFixture(segmentZstdWindow)
	account := codexCompressionEnabledAccount()
	device := wireProfileTestAccount(true)
	c := newConvTestContext(t, body)
	pressure := streamPressure{at: time.Now(), cpu: true, memory: true, disk: true}
	auditResources.last.Store(&pressure)
	require.Equal(t, codexCompressionPolicy{}, codexPolicyFor(int64(len(body)), false))
	publishExtensionUpdates(map[string]string{extSmartResources: "true"})
	for _, p := range []streamPressure{pressure, {memory: true}, {cpu: true}, {disk: true}, {}} {
		p.at = time.Now()
		auditResources.last.Store(&p)
		require.Equal(t, p.compressionPolicy(false), codexPolicyFor(int64(len(body)), false))
		frame, encoding, err := compressPreparedCodexBody(context.Background(), c, device, chatgptCodexURL, body, body)
		require.NoError(t, err)
		require.Equal(t, "zstd", encoding)
		require.True(t, bytes.HasPrefix(frame, wantCodexZstdFrameHead))
		require.True(t, bytes.Equal(body, decodeZstd(t, frame)))
		for _, segmented := range []bool{false, true} {
			req := newCodexUpstreamTestRequest(t, chatgptCodexURL, body)
			bindOpenAIStreamUpload(req, body)
			if segmented {
				b := &segmentedOpenAIBody{source: body, parts: [][]byte{body[:123], body[123:]}}
				require.True(t, b.bind(req))
			}
			require.NoError(t, applyCodexRequestCompression(req, account))
			require.Equal(t, "zstd", req.Header.Get("Content-Encoding"))
			wire := readRequestBody(t, req.Body)
			require.NoError(t, req.Body.Close())
			require.EqualValues(t, len(wire), req.ContentLength)
			var header zstd.Header
			require.NoError(t, header.Decode(wire))
			require.True(t, header.HasCheckSum && header.HasFCS)
			require.EqualValues(t, segmentZstdWindow, header.WindowSize)
			require.EqualValues(t, len(body), header.FrameContentSize)
			require.True(t, bytes.Equal(body, decodeZstd(t, wire)))
		}
	}
	require.Equal(t, "balanced", SnapshotCodexOptimizations().Resources.Strategy)
}
