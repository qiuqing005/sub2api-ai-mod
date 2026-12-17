//go:build unit

package service

import (
	"bytes"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestStreamPressurePolicy(t *testing.T) {
	now := time.Now()
	p := streamPressure{}.update(now, 88, 65, 14)
	workers, _ := p.policy()
	require.Zero(t, workers)
	require.True(t, p.disk)
	p = p.update(now, 75, 90, 7)
	workers, _ = p.policy()
	require.EqualValues(t, 1, workers)
	require.True(t, p.disk)
	p = p.update(now, 55, 72, 3)
	workers, delay := p.policy()
	require.EqualValues(t, 4, workers)
	require.Less(t, delay, streamOffloadDelay)
	require.False(t, p.disk)
	p = p.update(now, -1, -1, -1)
	require.Equal(t, streamPressure{at: now}, p)
	require.Equal(t, 12.3, streamIOPressure("some avg10=12.30 avg60=0.01\nfull avg10=0"))
	for _, raw := range []string{"", "full avg10=3", "some avg10=NaN", "some avg10=-1", "some avg10=120"} {
		require.Equal(t, -1.0, streamIOPressure(raw))
	}
	var sampler streamGovernor
	sampler.requestSample(now)
	require.Eventually(t, func() bool { return sampler.last.Load() != nil }, 5*time.Second, time.Millisecond)
	snapshot := sampler.last.Load()
	sampler.requestSample(now.Add(time.Second))
	require.Same(t, snapshot, sampler.last.Load())
	require.Zero(t, sampler.current(now.Add(streamSampleMaxAge+1)))
}

func TestStreamPressureRetainsAuditOnFallback(t *testing.T) {
	old := runtimeExtensions.Swap(nil)
	defer runtimeExtensions.Store(old)
	last := auditResources.last.Load()
	defer auditResources.last.Store(last)
	publishExtensionUpdates(map[string]string{extSmartResources: "true", extStreamBodyDisk: "true", extStreamBodyZstd: "true"})
	raw := bytes.Repeat([]byte("abcdefgh"), streamFileMin/8)
	for _, tc := range []struct {
		name       string
		p          streamPressure
		wantPacked bool
	}{
		{"cpu", streamPressure{cpu: true}, false},
		{"io", streamPressure{disk: true}, true},
		{"combined", streamPressure{cpu: true, memory: true, disk: true}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.p.at = time.Now()
			auditResources.last.Store(&tc.p)
			b := RetainStreamAuditBody(raw, true)
			require.NotNil(t, b)
			defer b.Close()
			<-b.done
			require.Nil(t, b.file)
			require.Equal(t, tc.wantPacked, b.packed != nil)
			out, err := b.Bytes()
			require.NoError(t, err)
			require.True(t, bytes.Equal(raw, out))
			require.Equal(t, HashUsageRequestPayload(raw), b.PayloadHash())
		})
	}
	require.True(t, tryStreamWorker(1))
	defer streamBodyWorkers.Add(-1)
	require.False(t, tryStreamWorker(1))
	publishExtensionUpdates(map[string]string{extStreamBodyDisk: "false", extStreamBodyZstd: "false"})
	require.Nil(t, RetainStreamAuditBody(raw, false))
	require.Equal(t, "idle", resourceStats().Strategy)
}
