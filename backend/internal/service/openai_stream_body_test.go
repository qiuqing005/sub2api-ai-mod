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
		require.Equal(t, closeFirst, u.commit())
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
		require.Nil(t, u.data)
		_, err = r.GetBody()
		require.ErrorIs(t, err, http.ErrBodyReadAfterClose)
	}
}

func TestStreamAuditBodySkipsLargeIncompressibleTail(t *testing.T) {
	input := make([]byte, 2*maxPackedBody)
	_, _ = rand.New(rand.NewSource(31)).Read(input[streamWindow:])
	b := &StreamAuditBody{raw: input, size: len(input)}
	b.compress()
	require.Nil(t, b.packed)
	require.Same(t, &input[0], &b.raw[0])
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
