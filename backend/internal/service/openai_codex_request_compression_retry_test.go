//go:build unit

package service

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func backlogCode(n int) string {
	b := make([]byte, 0, n+128)
	for i := 0; len(b) < n; i++ {
		b = fmt.Appendf(b, `internal/service/worker_%02d.go:%d task=%08x elapsed=%dus state=completed `, i%41, 1+i%997, uint32(i*2654435761), i*73%10007)
	}
	return string(b[:n])
}

func retryLogBody(n int) []byte {
	return bytes.Replace(segmentedTextFixture(0), []byte(`"content":""`), []byte(`"content":"`+backlogCode(n)+`"`), 1)
}

func TestCodexFrameReuseRequiresExactWire(t *testing.T) {
	raw := retryLogBody(largeOpenAIRequestBytes)
	enc, err := codexRequestZstdEncoder()
	require.NoError(t, err)
	frame := codexCompressedFrame{wire: enc.EncodeAll(raw, nil)}
	var stale codexRetryFrame
	stale.remember(1, int64(len(raw)), codexFrameOptions{}, frame)
	require.NotZero(t, stale.size)
	stale.remember(1, int64(len(raw)), codexFrameOptions{}, codexCompressedFrame{wire: []byte("tiny")})
	require.Zero(t, stale.size)
	ctx := context.Background()
	for _, tc := range []string{"not armed", "account", "same buffer edit", "size", "fast", "device", "compact", "layout", "cancel", "invalid frame", "identical"} {
		t.Run(tc, func(t *testing.T) {
			candidate := bytes.Clone(raw)
			var r codexRetryFrame
			var opt codexFrameOptions
			account, size := int64(17), int64(len(raw))
			r.remember(account, size, opt, frame)
			if tc != "not armed" {
				r.allowReset()
			}
			cctx, cancel := context.WithCancel(ctx)
			defer cancel()
			switch tc {
			case "account":
				account++
			case "same buffer edit":
				candidate = raw
				candidate[len(raw)-10]++
				defer func() { candidate[len(raw)-10]-- }()
			case "size":
				size--
			case "fast":
				opt.fast = true
			case "device":
				opt.device = true
			case "compact":
				opt.compact = true
			case "layout":
				opt.segmented = true
			case "cancel":
				cancel()
			case "invalid frame":
				r.frame.wire = frame.wire[:len(frame.wire)-1]
			}
			got, ok := r.take(cctx, account, size, opt, candidate, nil)
			require.Equal(t, tc == "identical", ok)
			if ok {
				require.Same(t, &frame.wire[0], &got.wire[0])
			}
			_, ok = r.take(ctx, 17, int64(len(raw)), codexFrameOptions{}, raw, nil)
			require.False(t, ok)
		})
	}
}

type codexFrameUpstream struct {
	*openAIResetRetryUpstream
	frames []codexCompressedFrame
}

func (u *codexFrameUpstream) Do(req *http.Request, proxy string, id int64, concurrency int) (*http.Response, error) {
	upload := req.Body.(*openAIStreamUpload)
	u.frames = append(u.frames, codexCompressedFrame{wire: upload.data, blocks: upload.segments})
	resp, err := u.openAIResetRetryUpstream.Do(req, proxy, id, concurrency)
	// Keep the transport's original reader so commit exercises the same owner.
	req.Body = upload
	return resp, err
}

func TestCodexFrameReuseForwardBoundaries(t *testing.T) {
	original := runtimeExtensions.Swap(nil)
	defer runtimeExtensions.Store(original)
	last := auditResources.last.Load()
	defer auditResources.last.Store(last)
	for _, tc := range []struct {
		name           string
		attempts       int
		reuse, success bool
	}{
		{"headers", 2, true, true},
		{"device", 2, true, true},
		{"stream", 2, true, true},
		{"segments", 2, true, true},
		{"double reset", 2, true, false},
		{"visible", 1, false, false},
		{"tool prelude", 2, true, true},
		{"tool output", 1, false, false},
		{"tool done", 1, false, false},
		{"non replayable", 1, false, false},
		{"disabled", 2, false, true},
		{"repetitive", 2, false, true},
		{"memory pressure", 2, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			settings := map[string]string{extSmartResources: "true", extSegmentedZstd: "true"}
			if tc.name == "disabled" {
				settings[extSmartResources] = "false"
			}
			publishExtensionUpdates(settings)
			auditResources.last.Store(&streamPressure{at: time.Now(), memory: tc.name == "memory pressure"})
			var body []byte
			switch tc.name {
			case "segments":
				body = retryLogBody(segmentZstdWindow)
			case "repetitive":
				body = segmentedTextFixture(segmentMinBytes)
			default:
				body = retryLogBody(segmentMinBytes)
			}
			up := &codexFrameUpstream{openAIResetRetryUpstream: &openAIResetRetryUpstream{
				responses: []*http.Response{nil, openAIResetRetryStreamResponse("ok", io.NopCloser(strings.NewReader(openAIResetRetryCompletedStream)))},
				errors:    []error{syscall.ECONNRESET, nil},
			}}
			switch tc.name {
			case "visible", "stream", "tool prelude", "tool output", "tool done":
				output := ""
				if tc.name == "visible" {
					output = "data: {\"type\":\"response.output_text.delta\",\"delta\":\"visible\"}\n\n"
				} else if strings.HasPrefix(tc.name, "tool ") {
					output = "data: {\"type\":\"response.output_item.added\",\"item\":{\"type\":\"function_call\",\"name\":\"test\",\"call_id\":\"fc_1\"}}\n\n"
					switch tc.name {
					case "tool output":
						output += `data: {"type":"response.function_call_arguments.delta","delta":"{}"}` + "\n\n"
					case "tool done":
						output += `data: {"type":"response.output_item.done","item":{"type":"function_call","arguments":""}}` + "\n\n"
					}
				}
				up.errors[0] = nil
				up.responses[0] = openAIResetRetryStreamResponse("first", &openAIStreamReadThenErrorCloser{reader: strings.NewReader(output), err: syscall.ECONNRESET})
			case "non replayable":
				up.clearGetBody = true
			case "double reset":
				up.errors[1] = syscall.ECONNRESET
				up.responses[1] = nil
			}
			c, _, _, svc := newOpenAIResetRetryForward(t, up, nil)
			a := newOpenAIResetRetryAccount()
			a.Extra = map[string]any{"codex_request_compression": true}
			if tc.name == "device" {
				a = wireProfileTestAccount(true)
			}
			before := codexTestBucket(len(body)).Compression
			commits := 0
			_, err := svc.ForwardWithStreamCommit(c.Request.Context(), c, a, body, func() {
				commits++
				req := up.requests[len(up.requests)-1]
				_, replayErr := req.GetBody()
				require.ErrorIs(t, replayErr, http.ErrBodyReadAfterClose)
				if slot, ok := req.Context().Value(codexFrameKey{}).(*codexRetryFrame); ok {
					require.Zero(t, slot.frame.size())
				}
			})
			require.Equal(t, tc.success, err == nil, "%v", err)
			require.Len(t, up.requests, tc.attempts)
			metrics := SnapshotTrafficConnection(c, time.Time{})
			require.NotNil(t, metrics.Transport)
			require.Equal(t, "zstd", metrics.Transport.Encoding)
			require.NotNil(t, metrics.Transport.RawBytes)
			require.EqualValues(t, len(up.bodies[tc.attempts-1]), *metrics.Transport.WireBytes)
			require.Greater(t, *metrics.Transport.RawBytes, *metrics.Transport.WireBytes)
			var compressed int
			for _, stage := range metrics.Stages {
				if stage.Kind == "compress" {
					compressed++
					require.EqualValues(t, compressed, stage.Attempt)
				}
			}
			require.Equal(t, tc.attempts, compressed)
			require.LessOrEqual(t, commits, 1)
			if tc.success || tc.name == "visible" || tc.name == "tool output" {
				require.Equal(t, 1, commits)
			} else if tc.name == "tool done" {
				// An empty completion blocks replay but is not visible TTFT.
				require.Zero(t, commits)
			}
			after := codexTestBucket(len(body)).Compression
			require.EqualValues(t, tc.attempts, after.Seen-before.Seen)
			require.Equal(t, tc.reuse, after.Reused-before.Reused == 1)
			for _, req := range up.requests {
				require.Equal(t, "zstd", req.Header.Get("Content-Encoding"))
				if slot, ok := req.Context().Value(codexFrameKey{}).(*codexRetryFrame); ok {
					require.Zero(t, slot.frame.size())
				}
			}
			if tc.attempts == 2 {
				require.True(t, bytes.Equal(up.bodies[0], up.bodies[1]))
				if tc.name == "segments" && segmentCodecAvailable {
					require.NotNil(t, up.frames[0].blocks)
					require.Same(t, up.frames[0].blocks, up.frames[1].blocks)
				} else {
					require.Equal(t, tc.reuse, &up.frames[0].wire[0] == &up.frames[1].wire[0])
				}
			}
		})
	}
}
