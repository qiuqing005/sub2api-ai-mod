package service

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestOpsSlowRequestBodyPreservesLongPromptAndOptions(t *testing.T) {
	prompt := strings.Repeat("long original prompt ", 20000)
	body, err := json.Marshal(map[string]any{
		"input": prompt, "max_tokens": 128000, "large_id": json.Number("9007199254740993"),
		"authorization": "Bearer dont-store", "nested": map[string]any{"api_key": "private-key", "password": "secret"},
		"tools": []any{map[string]any{"code": "print('hello')"}},
	})
	require.NoError(t, err)
	compressed, status := encodeSlowRequestBody(body, int64(len(body)))
	require.Equal(t, "captured_credentials_redacted", status)
	zr, err := gzip.NewReader(bytes.NewReader(compressed))
	require.NoError(t, err)
	decoded, err := io.ReadAll(zr)
	require.NoError(t, err)
	require.NoError(t, zr.Close())
	require.Equal(t, prompt, gjson.GetBytes(decoded, "input").String())
	require.EqualValues(t, 128000, gjson.GetBytes(decoded, "max_tokens").Int())
	require.Equal(t, "9007199254740993", gjson.GetBytes(decoded, "large_id").Raw)
	require.Equal(t, "print('hello')", gjson.GetBytes(decoded, "tools.0.code").String())
	require.NotContains(t, string(decoded), "private-key")
	require.NotContains(t, string(decoded), "dont-store")
	require.NotContains(t, string(decoded), `"secret"`)
}

func TestOpsSlowRequestBodyExplicitOmission(t *testing.T) {
	for _, tc := range []struct {
		body   string
		size   int64
		status string
	}{
		{"{}", OpsSlowRequestBodyLimit + 1, "omitted_body_limit"},
		{"{}", 3, "omitted_incomplete_body"},
		{"{{", 2, "omitted_invalid_json"},
	} {
		compressed, status := encodeSlowRequestBody([]byte(tc.body), tc.size)
		require.Nil(t, compressed)
		require.Equal(t, tc.status, status)
	}
}

func TestOpsSlowRequestTraceDoesNotTreatMetadataAsFirstOutput(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	trace := &OpsSlowRequestTrace{Started: time.Now().Add(-time.Second)}
	c.Set(OpsSlowRequestTraceKey, trace)
	RecordOpsSlowAnthropicEvent(c, &apicompat.AnthropicStreamEvent{Type: "message_start"})
	RecordOpsSlowAnthropicEvent(c, &apicompat.AnthropicStreamEvent{Type: "ping"})
	require.NotNil(t, trace.FirstEventMs)
	require.Nil(t, trace.FirstThinkingMs)
	require.Nil(t, trace.FirstTextMs)
	var event apicompat.AnthropicStreamEvent
	require.NoError(t, json.Unmarshal([]byte(`{"type":"content_block_delta","delta":{"type":"thinking_delta","thinking":"visible summary"}}`), &event))
	RecordOpsSlowAnthropicEvent(c, &event)
	require.NotNil(t, trace.FirstThinkingMs)
	require.Nil(t, trace.FirstTextMs)
	require.Equal(t, 1, trace.EventCounts["content_block_delta:thinking_delta"])
	raw, err := json.Marshal(trace)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "visible summary")
}

func TestOpsSlowRequestThresholdUsesFirstOutputNotStreamDuration(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	require.False(t, IsSlowRequestDiagnostic(c, 11*time.Second), "duration alone cannot establish slow first output")
	c.Set(OpsSlowRequestTraceKey, &OpsSlowRequestTrace{ClientStream: true, Upstream: map[string]any{"stream": true}})
	require.True(t, IsSlowRequestDiagnostic(c, 11*time.Second))
	c.Set(OpsTimeToFirstTokenMsKey, int64(1000))
	require.False(t, IsSlowRequestDiagnostic(c, 10*time.Minute))
	c.Set(OpsRequestToFirstVisibleMsKey, int64(18000))
	require.True(t, IsSlowRequestDiagnostic(c, 20*time.Second))
}

func TestOpsSlowRequestQueueDropsWithoutBlocking(t *testing.T) {
	sink := &opsSlowRequestSink{queue: make(chan opsSlowRequestJob, 1)}
	entry := &OpsSlowRequestDiagnostic{Metadata: json.RawMessage(`{}`)}
	require.True(t, sink.enqueue(entry, []byte(`{}`)))
	started := time.Now()
	require.False(t, sink.enqueue(entry, []byte(`{}`)))
	require.Less(t, time.Since(started), time.Second)
	require.EqualValues(t, 1, sink.dropped.Load())
	require.EqualValues(t, 516, sink.queuedBytes.Load())
	sink.queuedBytes.Store(opsSlowQueueBytesLimit)
	require.False(t, sink.enqueue(entry, []byte(`{}`)))
	require.EqualValues(t, opsSlowQueueBytesLimit, sink.queuedBytes.Load())
}

type slowRequestRepoFixture struct {
	OpsRepository
	entry      *OpsSlowRequestDiagnostic
	saved      chan *OpsSlowRequestDiagnostic
	lastReadID string
}

func (r *slowRequestRepoFixture) InsertSlowRequestDiagnostic(_ context.Context, entry *OpsSlowRequestDiagnostic) error {
	r.saved <- entry
	return nil
}
func (r *slowRequestRepoFixture) GetSlowRequestDiagnostic(_ context.Context, id string) (*OpsSlowRequestDiagnostic, error) {
	r.lastReadID = id
	return r.entry, nil
}

func TestOpsSlowRequestLookupSupportsUsageLogIDPrefixes(t *testing.T) {
	for _, id := range []string{"client:fixture-id", "local:fixture-id", "fixture-id"} {
		t.Run(id, func(t *testing.T) {
			repo := &slowRequestRepoFixture{entry: &OpsSlowRequestDiagnostic{ExpiresAt: time.Now().Add(time.Hour)}}
			svc := NewOpsService(repo, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
			_, err := svc.GetSlowRequestDiagnostic(context.Background(), id)
			require.NoError(t, err)
			require.Equal(t, "fixture-id", repo.lastReadID)
		})
	}
}
func (r *slowRequestRepoFixture) CleanupSlowRequestDiagnostics(context.Context) error { return nil }

func TestOpsSlowRequestAsyncPersistenceAndExpiredRead(t *testing.T) {
	repo := &slowRequestRepoFixture{saved: make(chan *OpsSlowRequestDiagnostic, 1)}
	sink := newOpsSlowRequestSink(repo)
	t.Cleanup(sink.stop)
	entry := &OpsSlowRequestDiagnostic{BodyBytes: 2, Metadata: json.RawMessage(`{}`), ExpiresAt: time.Now().Add(time.Hour)}
	require.True(t, sink.enqueue(entry, []byte(`{}`)))
	select {
	case stored := <-repo.saved:
		repo.entry = stored
	case <-time.After(2 * time.Second):
		t.Fatal("diagnostic not persisted")
	}
	svc := NewOpsService(repo, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	got, err := svc.GetSlowRequestDiagnostic(context.Background(), "client:test-request")
	require.NoError(t, err)
	require.JSONEq(t, `{}`, string(got.RequestBody))
	repo.entry.ExpiresAt = time.Now().Add(-time.Second)
	_, err = svc.GetSlowRequestDiagnostic(context.Background(), "test-request")
	require.ErrorIs(t, err, ErrSlowRequestDiagnosticNotFound)
}

func TestOpsSlowRequestRejectsCorruptOrOversizeStoredBodies(t *testing.T) {
	var buf bytes.Buffer
	z := gzip.NewWriter(&buf)
	_, err := io.WriteString(z, strings.Repeat("x", OpsSlowRequestBodyLimit+1))
	require.NoError(t, err)
	require.NoError(t, z.Close())
	for _, body := range [][]byte{[]byte("invalid gzip"), buf.Bytes()} {
		repo := &slowRequestRepoFixture{entry: &OpsSlowRequestDiagnostic{BodyGZIP: body, ExpiresAt: time.Now().Add(time.Hour)}}
		svc := NewOpsService(repo, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
		_, err := svc.GetSlowRequestDiagnostic(context.Background(), "request")
		require.Error(t, err)
	}
}
