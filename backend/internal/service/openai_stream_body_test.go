//go:build unit

package service

import (
	"bytes"
	"io"
	"math/rand"
	"net/http"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/pkg/sealedtemp"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestStreamAuditBodyStorage(t *testing.T) {
	old := runtimeExtensions.Swap(nil)
	t.Cleanup(func() { runtimeExtensions.Store(old) })
	raw := bytes.Repeat([]byte("abcdefgh"), streamFileMin/8+1)
	require.Nil(t, RetainStreamAuditBody(raw, true))
	publishExtensionUpdates(map[string]string{extStreamBodyZstd: "true", extStreamBodyDisk: "true"})
	require.Nil(t, RetainStreamAuditBody(raw[:streamCompressMin-1], true))
	for _, tc := range []struct {
		name string
		size int
	}{
		{"short", streamCompressMin},
		{"zstd", streamCompressMin},
		{"disk", len(raw)},
		{"fallback", len(raw)},
		{"unavailable", len(raw)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name == "disk" && runtime.GOOS != "linux" {
				t.Skip("Linux scratch files")
			}
			if tc.name == "fallback" || tc.name == "unavailable" {
				t.Setenv("TMPDIR", t.TempDir()+"/missing")
			}
			if tc.name == "unavailable" {
				publishExtensionUpdates(map[string]string{extStreamBodyZstd: "false"})
			}
			body := raw[:tc.size:tc.size]
			b := RetainStreamAuditBody(body, true)
			require.NotNil(t, b)
			defer b.Close()
			if tc.name != "short" {
				<-b.done
			}
			got, err := b.Bytes()
			require.NoError(t, err)
			require.True(t, bytes.Equal(body, got))
			require.Equal(t, HashUsageRequestPayload(body), b.PayloadHash())
			require.Equal(t, tc.name == "disk", b.file != nil)
			require.Equal(t, tc.name == "zstd" || tc.name == "fallback", b.packed != nil)
			require.Equal(t, tc.name == "short" || tc.name == "unavailable", b.raw != nil)
		})
	}
}

func TestStreamAuditBodyPoolLimits(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux scratch files")
	}
	old := runtimeExtensions.Swap(nil)
	defer runtimeExtensions.Store(old)
	publishExtensionUpdates(map[string]string{extStreamBodyZstd: "true", extStreamBodyDisk: "true"})
	settings := &SettingService{}
	apply := func(policy MemorySettings) {
		settings.memory.mu.Lock()
		defer settings.memory.mu.Unlock()
		settings.memory.applyLocked(policy)
	}
	wait := func(state string) {
		require.Eventually(t, func() bool {
			return settings.MemoryStats().Disk.State == state
		}, 5*time.Second, time.Millisecond)
	}
	defer func() {
		apply(defaultMemorySettings())
		wait("on_demand")
	}()
	policy := defaultMemorySettings()
	policy.DiskMiB, policy.ExtraMiB, policy.MinFreeMiB = 33, 32, 1
	policy.Preallocate = true
	apply(policy)
	wait("ready")
	input := bytes.Repeat([]byte("12345678"), streamFileMin/8)
	retain := func() *StreamAuditBody {
		body := RetainStreamAuditBody(input, false)
		require.NotNil(t, body)
		<-body.done
		return body
	}
	first := retain()
	defer first.Close()
	require.NotNil(t, first.file)
	before := sealedtemp.Snapshot()
	second := retain()
	defer second.Close()
	require.Nil(t, second.file)
	require.NotEmpty(t, second.packed)
	require.Equal(t, before.Fallbacks+1, settings.MemoryStats().Disk.Fallbacks)
	policy.AllowOverflow = true
	apply(policy)
	third := retain()
	defer third.Close()
	require.NotNil(t, third.file)
	require.Positive(t, settings.MemoryStats().Disk.Overflow)
	policy.AllowOverflow, policy.Preallocate, policy.DiskMiB = false, false, 1
	apply(policy)
	for _, body := range []*StreamAuditBody{third, second, first} {
		got, err := body.Bytes()
		require.NoError(t, err)
		require.True(t, bytes.Equal(input, got))
		body.Close()
	}
	wait("on_demand")
	require.Zero(t, settings.MemoryStats().Disk.Used)
	require.Zero(t, settings.MemoryStats().Disk.Locked)
}

func TestOpenAIStreamUploadKeepsInFlightReaderAndPrecommitReplay(t *testing.T) {
	input := bytes.Repeat([]byte("a"), largeOpenAIRequestBytes)
	for _, closeFirst := range []bool{true, false} {
		r := &http.Request{}
		bindLargeOpenAIUpload(r, input)
		u := r.Body.(*openAIStreamUpload)
		if closeFirst {
			require.NoError(t, u.Close())
		}
		replay, err := r.GetBody()
		require.NoError(t, err)
		require.False(t, u.commit())
		if !closeFirst {
			n, err := io.Copy(io.Discard, u)
			require.NoError(t, err)
			require.Equal(t, int64(len(input)), n)
			require.NoError(t, u.Close())
		}
		n, err := io.Copy(io.Discard, replay)
		require.NoError(t, err)
		require.Equal(t, int64(len(input)), n)
		require.NoError(t, replay.Close())
		require.True(t, u.commit())
		require.Nil(t, u.data)
		_, err = r.GetBody()
		require.ErrorIs(t, err, http.ErrBodyReadAfterClose)
	}
}

func TestOpenAIStreamUploadRedirectRetainsReplayUntilClose(t *testing.T) {
	original := &http.Request{}
	bindOpenAIStreamUpload(original, []byte("original"))
	require.NoError(t, original.Body.Close())
	wire := &http.Request{}
	bindOpenAIStreamUpload(wire, []byte("wire"))
	require.NoError(t, wire.Body.Close())
	replay, err := wire.GetBody()
	require.NoError(t, err)
	sent := &http.Request{Body: replay}
	require.False(t, commitOpenAIUploads(original, sent))
	for _, req := range []*http.Request{original, wire} {
		_, err := req.GetBody()
		require.ErrorIs(t, err, http.ErrBodyReadAfterClose)
	}
	require.Equal(t, "wire", string(readRequestBody(t, replay)))
	require.NoError(t, replay.Close())
	require.NoError(t, replay.Close())
	_, err = replay.Read(make([]byte, 1))
	require.ErrorIs(t, err, http.ErrBodyReadAfterClose)
	require.True(t, commitOpenAIUploads(original, sent))
}

func TestStreamAuditBodySkipsLargeIncompressibleTail(t *testing.T) {
	input := make([]byte, 2*maxPackedBody)
	_, _ = rand.New(rand.NewSource(31)).Read(input[streamWindow:])
	b := &StreamAuditBody{raw: input, size: len(input)}
	b.compress()
	require.Nil(t, b.packed)
	require.Same(t, &input[0], &b.raw[0])
}

type auditMemoryPausedWriter struct {
	started chan struct{}
	stop    <-chan struct{}
	written int
}

func (w *auditMemoryPausedWriter) Write(p []byte) (int, error) {
	if w.written == 0 {
		close(w.started)
		<-w.stop
	}
	w.written += len(p)
	return len(p), nil
}

func TestStreamAuditMemoryStopDuringWrite(t *testing.T) {
	raw := bytes.Repeat([]byte("a"), 3*streamWindow+1)
	for _, operation := range []string{"close", "bytes", "hash"} {
		t.Run(operation, func(t *testing.T) {
			b := &StreamAuditBody{raw: raw, size: len(raw), stop: make(chan struct{}), done: make(chan struct{})}
			w := &auditMemoryPausedWriter{started: make(chan struct{}), stop: b.stop}
			var completed bool
			b.timer = time.AfterFunc(0, func() {
				defer close(b.done)
				completed = b.writeChunks(w)
			})
			defer b.Close()
			<-w.started
			switch operation {
			case "close":
				b.Close()
				require.Nil(t, b.raw)
			case "bytes", "hash":
				if operation == "hash" {
					require.Equal(t, HashUsageRequestPayload(raw), b.PayloadHash())
				}
				got, err := b.Bytes()
				require.NoError(t, err)
				require.Same(t, &raw[0], &got[0])
				require.Equal(t, HashUsageRequestPayload(raw), b.PayloadHash())
			}
			require.False(t, completed)
			require.Equal(t, streamWindow, w.written)
		})
	}
}

func TestStreamAuditMemoryStoppedCompressionKeepsOriginal(t *testing.T) {
	raw := bytes.Repeat([]byte("a"), 3*streamWindow+1)
	b := &StreamAuditBody{raw: raw, size: len(raw), stop: make(chan struct{})}
	close(b.stop)
	b.compress()
	require.Nil(t, b.packed)
	require.Same(t, &raw[0], &b.raw[0])
}

func TestStreamAuditFramesOwnedAndBounded(t *testing.T) {
	old := runtimeExtensions.Swap(nil)
	defer runtimeExtensions.Store(old)
	publishExtensionUpdates(map[string]string{extStreamBodyZstd: "true"})
	raw := make([]byte, streamCompressMin+91)
	rng := rand.New(rand.NewSource(45))
	for off := 0; off < len(raw); off += streamWindow {
		_, err := rng.Read(raw[off:min(off+streamWindow/3, len(raw))])
		require.NoError(t, err)
	}
	b := RetainStreamAuditBody(raw, true)
	require.NotNil(t, b)
	defer b.Close()
	<-b.done
	require.Nil(t, b.raw)
	require.Len(t, b.packed, streamCompressMin/streamWindow+1)
	other := &StreamAuditBody{raw: make([]byte, len(raw)), size: len(raw)}
	other.compress()
	for range 2 {
		got, err := b.Bytes()
		require.NoError(t, err)
		require.True(t, bytes.Equal(raw, got))
	}
	b.packed[1] = b.packed[len(b.packed)-1]
	_, err := b.Bytes()
	require.Error(t, err)
}

func TestStreamAuditBusySlotRetryAndClose(t *testing.T) {
	old := runtimeExtensions.Swap(nil)
	defer runtimeExtensions.Store(old)
	publishExtensionUpdates(map[string]string{extStreamBodyZstd: "true"})
	raw := bytes.Repeat([]byte("a"), streamCompressMin)
	for _, mode := range []string{"slot freed", "client done", "still busy", "disabled"} {
		t.Run(mode, func(t *testing.T) {
			publishExtensionUpdates(map[string]string{extStreamBodyZstd: "true"})
			require.Zero(t, streamBodyWorkers.Load())
			streamBodyWorkers.Store(maxStreamWorkers)
			defer streamBodyWorkers.Store(0)
			b := RetainStreamAuditBody(raw, true)
			require.NotNil(t, b)
			defer b.Close()
			require.Eventually(t, func() bool { return len(streamBodyWaiters) == 1 }, 2*time.Second, time.Millisecond)
			switch mode {
			case "slot freed":
				streamBodyWorkers.Add(-1)
			case "client done":
				b.finish()
			case "disabled":
				publishExtensionUpdates(map[string]string{extStreamBodyZstd: "false"})
				streamBodyWorkers.Add(-1)
			}
			select {
			case <-b.done:
			case <-time.After(2 * time.Second):
				t.Fatal("busy slot did not finish")
			}
			require.Empty(t, streamBodyWaiters)
			require.Equal(t, mode == "slot freed", b.packed != nil)
			got, err := b.Bytes()
			require.NoError(t, err)
			require.True(t, bytes.Equal(raw, got))
		})
	}
}

func TestOpenAILargeStreamCommitAfterRetry(t *testing.T) {
	initial := "data: {\"type\":\"response.created\",\"response\":{\"status\":\"in_progress\"}}\n\n"
	reset := func(data string) *http.Response {
		return openAIResetRetryStreamResponse("reset", &openAIStreamReadThenErrorCloser{reader: strings.NewReader(data), err: syscall.ECONNRESET})
	}
	u := &openAIResetRetryUpstream{responses: []*http.Response{
		reset(initial),
		openAIResetRetryStreamResponse("ok", io.NopCloser(strings.NewReader(openAIResetRetryCompletedStream))),
	}}
	c, rec, body, svc := newOpenAIResetRetryForward(t, u, nil)
	body = bytes.Replace(body, []byte(`"hi"`), []byte(`"`+strings.Repeat("x", 2<<20)+`"`), 1)
	// Only one materialized upstream copy fits. The handler's ingress
	// reservation is separate in this service-level fixture.
	ctx, release := httputil.WithRequestBodyMemoryBudget(c.Request.Context(), httputil.NewBodyMemoryBudget(int64(len(body))+65536))
	defer release()
	c.Request = c.Request.WithContext(ctx)
	commits := 0
	result, err := svc.ForwardWithStreamCommit(c.Request.Context(), c, newOpenAIResetRetryAccount(), body, func() {
		commits++
		require.Len(t, u.requests, 2)
		require.True(t, rec.Flushed)
		require.Contains(t, rec.Body.String(), "recovered")
	})
	require.NoError(t, err)
	require.Equal(t, 1, commits)
	require.Equal(t, 5, result.Usage.InputTokens)
	require.Len(t, u.bodies, 2)
	require.True(t, bytes.Equal(u.bodies[0], u.bodies[1]))
	require.Equal(t, gjson.False, gjson.GetBytes(u.bodies[0], "store").Type)
	require.True(t, gjson.GetBytes(u.bodies[0], "stream").Bool())
	require.False(t, gjson.GetBytes(body, "store").Exists())

	after := &openAIResetRetryUpstream{responses: []*http.Response{
		reset("data: {\"type\":\"response.output_text.delta\",\"delta\":\"partial\"}\n\n"),
	}}
	c, _, _, svc = newOpenAIResetRetryForward(t, after, nil)
	_, err = svc.ForwardWithStreamCommit(c.Request.Context(), c, newOpenAIResetRetryAccount(), body, func() { commits++ })
	require.Error(t, err)
	require.Equal(t, 2, commits)
	require.Len(t, after.requests, 1)
}
