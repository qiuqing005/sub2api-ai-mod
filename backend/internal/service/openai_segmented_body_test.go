//go:build unit

package service

import (
	"bytes"
	"context"
	"io"
	"math/rand"
	"net/http"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/klauspost/compress/zstd"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func segmentedTextFixture(n int) []byte {
	return []byte(`{"model":"gpt-5.1","stream":true,"input":[{"role":"user","content":"first"},{"role":"assistant","content":"second"},{"role":"user","content":"` + strings.Repeat("a", n) + `"}]}`)
}

func TestSegmentedResponsesWireAndPrecommitReplay(t *testing.T) {
	for _, layout := range []string{"input last", "input first", "single edit", "explicit store", "escaped"} {
		t.Run(layout, func(t *testing.T) {
			body := segmentedTextFixture(segmentMinBytes)
			switch layout {
			case "input first":
				body = []byte(`  {"input":` + gjson.GetBytes(body, "input").Raw + `,"stream":true,"model":"gpt-5.1"}` + "\n")
			case "single edit":
				body = bytes.Replace(body, []byte(`"stream"`), []byte(`"instructions":"keep","stream"`), 1)
			case "explicit store":
				body = bytes.Replace(body, []byte(`"stream"`), []byte(`"store":true,"stream"`), 1)
			case "escaped":
				body = bytes.Replace(body, []byte("aaaa"), []byte(`\u4e2d\n\\\"`), 1)
			}
			v := newOpenAIRequestView(body)
			if !v.HasInstructions {
				v.MarkPatchSet("instructions", "example <>&\n")
			}
			v.MarkPatchSet("store", false)
			want, err := v.ApplyPatches(context.Background())
			require.NoError(t, err)
			b := v.segmentBody()
			require.NotNil(t, b)
			require.Same(t, &body[v.Input.Index], &b.input[0])
			require.True(t, bytes.Equal(want, b.bytes()))
			require.Equal(t, gjson.GetBytes(want, "instructions").Raw, v.InstructionsRaw)
			req := newCodexUpstreamTestRequest(t, chatgptCodexURL, body)
			bindLargeOpenAIUpload(req, body)
			require.True(t, b.bind(req))
			require.Equal(t, int64(len(want)), req.ContentLength)
			replay, err := req.GetBody()
			require.NoError(t, err)
			defer replay.Close()
			require.True(t, bytes.Equal(want, readRequestBody(t, req.Body)))
			require.NoError(t, req.Body.Close())
			u := req.Body.(*openAIStreamUpload)
			require.False(t, u.commit(), "the replay reader is still in flight")
			require.Nil(t, u.segments)
			require.True(t, bytes.Equal(want, readRequestBody(t, replay)))
			require.NoError(t, replay.Close())
			require.True(t, u.commit())
			_, err = req.GetBody()
			require.ErrorIs(t, err, http.ErrBodyReadAfterClose)
		})
	}
}

type segmentProbeUpstream struct {
	*openAIResetRetryUpstream
	segmented []bool
}

func (u *segmentProbeUpstream) Do(req *http.Request, proxy string, id int64, concurrency int) (*http.Response, error) {
	upload, _ := req.Body.(*openAIStreamUpload)
	u.segmented = append(u.segmented, upload != nil && upload.SegmentedUpload())
	return u.openAIResetRetryUpstream.Do(req, proxy, id, concurrency)
}

func TestSegmentedResponsesForward(t *testing.T) {
	old := runtimeExtensions.Swap(nil)
	t.Cleanup(func() { runtimeExtensions.Store(old) })
	fixture := segmentedTextFixture(segmentMinBytes)
	run := func(t *testing.T, body []byte, enabled bool, wantSegments bool) []byte {
		publishExtensionUpdates(map[string]string{extSegmentedJSON: strconv.FormatBool(enabled)})
		up := &segmentProbeUpstream{openAIResetRetryUpstream: &openAIResetRetryUpstream{
			responses: []*http.Response{
				openAIResetRetryStreamResponse("reset", &openAIStreamReadThenErrorCloser{reader: strings.NewReader(""), err: syscall.ECONNRESET}),
				openAIResetRetryStreamResponse("ok", io.NopCloser(strings.NewReader(openAIResetRetryCompletedStream))),
			},
		}}
		c, rec, _, svc := newOpenAIResetRetryForward(t, up, nil)
		ctx, release := httputil.WithRequestBodyMemoryBudget(c.Request.Context(), httputil.NewBodyMemoryBudget(16<<20))
		defer release()
		c.Request = c.Request.WithContext(ctx)
		commits := 0
		result, err := svc.ForwardWithStreamCommit(ctx, c, newOpenAIResetRetryAccount(), body, func() {
			commits++
			require.True(t, rec.Flushed)
		})
		require.NoError(t, err)
		require.Equal(t, 5, result.Usage.InputTokens)
		require.Equal(t, 1, commits)
		require.Equal(t, []bool{wantSegments, wantSegments}, up.segmented)
		require.Len(t, up.bodies, 2)
		require.True(t, bytes.Equal(up.bodies[0], up.bodies[1]))
		if !isOpenAICompatMessagesBridgeBody(up.bodies[0]) {
			require.NotEmpty(t, up.requests[0].Header.Get("originator"))
		}
		require.Equal(t, "model="+gjson.GetBytes(up.bodies[0], "model").String(), up.requests[0].Header.Get(openAICodexRoutingHintHeader))
		return up.bodies[0]
	}
	for _, tc := range []struct {
		name    string
		extra   string
		segment bool
	}{
		{"ordinary", "", true},
		{"already instructed", `"instructions":"keep",`, true},
		{"explicit store", `"store":true,`, true},
		{"replaced legacy marker", `"instructions":["<sub2api-claude-code-todo-guard>"],`, true},
		{"tools", `"tools":[{"type":"function","name":"test","parameters":{"type":"object"}}],`, false},
		{"duplicate", `"model":"gpt-5.1",`, false},
		{"metadata", `"metadata":{"key":"value"},`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := bytes.Replace(fixture, []byte(`"input":`), []byte(tc.extra+`"input":`), 1)
			before := run(t, body, false, false)
			got := run(t, body, true, tc.segment && canReuseOpenAIJSONWire(body))
			require.True(t, bytes.Equal(before, got), "wire body changed")
			require.Equal(t, gjson.False, gjson.GetBytes(got, "store").Type)
			require.True(t, gjson.GetBytes(got, "stream").Bool())
			require.True(t, gjson.GetBytes(body, "input.2.content").Str == gjson.GetBytes(got, "input.2.content").Str)
		})
	}
	for _, tc := range []struct {
		name, history, field, value string
	}{
		{"compaction", `{"type":"compaction","encrypted_content":"opaque"}`, `input.#(type=="compaction").encrypted_content`, "opaque"},
		{"trigger", `{"type":"compaction_trigger"}`, "input.3.type", "compaction_trigger"},
		{"hosted search", `{"type":"web_search_call","status":"completed","action":{"type":"search","query":"example","sources":[{"url":"https://example.invalid/source","sequence":9007199254740993}]}}`, `input.#(type=="web_search_call").action.sources.0.sequence`, "9007199254740993"},
		{"tool history", `{"type":"function_call","call_id":"call_a","name":"local","arguments":"{\"value\":1}"},{"type":"function_call_output","call_id":"call_a","output":"result"}`, `input.#(type=="function_call_output").output`, "result"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := bytes.Replace(fixture, []byte(`"input":[`), []byte(`"input":[`+tc.history+`,`), 1)
			before := run(t, body, false, false)
			got := run(t, body, true, false)
			require.True(t, bytes.Equal(before, got), "complex history changed on fallback")
			require.Equal(t, tc.value, gjson.GetBytes(got, tc.field).String())
		})
	}
}

func TestSegmentedResponsesZstd(t *testing.T) {
	old := runtimeExtensions.Swap(nil)
	t.Cleanup(func() { runtimeExtensions.Store(old) })
	acct := codexCompressionEnabledAccount()
	body := segmentedTextFixture(segmentZstdWindow)
	require.False(t, segmentedResponsesEnabled(acct, len(body)))
	publishExtensionUpdates(map[string]string{extSegmentedZstd: "true"})
	require.True(t, segmentedResponsesEnabled(acct, len(body)))
	require.False(t, segmentedResponsesEnabled(acct, segmentZstdWindow-1))
	require.False(t, segmentedResponsesEnabled(newOpenAIResetRetryAccount(), len(body)))
	view := newOpenAIRequestView(body)
	view.MarkPatchSet("instructions", "local")
	view.MarkPatchSet("store", false)
	b := view.segmentBody()
	require.NotNil(t, b)
	req := newCodexUpstreamTestRequest(t, chatgptCodexURL, body)
	bindLargeOpenAIUpload(req, body)
	require.True(t, b.bind(req))
	original := req
	req = req.WithContext(context.Background())
	require.NoError(t, applyCodexRequestCompression(req, acct))
	require.Equal(t, "zstd", req.Header.Get("Content-Encoding"))
	wire := readRequestBody(t, req.Body)
	require.Equal(t, int64(len(wire)), req.ContentLength)
	require.True(t, bytes.Equal(b.bytes(), decodeZstd(t, wire)))
	replay, err := req.GetBody()
	require.NoError(t, err)
	defer replay.Close()
	require.True(t, bytes.Equal(wire, readRequestBody(t, replay)))
	require.NoError(t, replay.Close())
	legacy, err := codexRequestZstdEncoder()
	require.NoError(t, err)
	var h, ref zstd.Header
	require.NoError(t, h.Decode(wire))
	require.NoError(t, ref.Decode(legacy.EncodeAll(b.bytes(), nil)))
	require.Equal(t, ref.FrameContentSize, h.FrameContentSize)
	require.Equal(t, ref.HasFCS, h.HasFCS)
	require.Equal(t, ref.HasCheckSum, h.HasCheckSum)
	require.Equal(t, ref.SingleSegment, h.SingleSegment)
	require.Equal(t, ref.WindowSize, h.WindowSize)
	require.NoError(t, req.Body.Close())
	require.True(t, commitOpenAIUploads(original, req))
	for _, r := range []*http.Request{original, req} {
		_, err = r.GetBody()
		require.ErrorIs(t, err, http.ErrBodyReadAfterClose)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = b.encodeZstd(ctx)
	require.ErrorIs(t, err, context.Canceled)
}

func TestSegmentedResponsesRejectChangedWire(t *testing.T) {
	body := segmentedTextFixture(segmentMinBytes)
	view := newOpenAIRequestView(body)
	view.MarkPatchSet("model", "gpt-5.4")
	view.MarkPatchSet("store", false)
	b := view.segmentBody()
	require.NotNil(t, b)
	other := bytes.Replace(body, []byte("gpt-5.1"), []byte("gpt-5.2"), 1)
	for _, tc := range []struct {
		body []byte
		enc  string
	}{{other, ""}, {body, "zstd"}} {
		req := newCodexUpstreamTestRequest(t, chatgptCodexURL, tc.body)
		bindLargeOpenAIUpload(req, tc.body)
		req.Header.Set("Content-Encoding", tc.enc)
		require.False(t, b.bind(req))
		require.True(t, bytes.Equal(tc.body, readRequestBody(t, req.Body)))
		require.NoError(t, req.Body.Close())
	}
	require.Equal(t, "gpt-5.4", gjson.GetBytes(b.bytes(), "model").Str)
}

func TestSegmentedZstdBlocksSurviveEncoderReuse(t *testing.T) {
	raw := make([]byte, segmentZstdWindow+321)
	_, err := rand.New(rand.NewSource(24)).Read(raw)
	require.NoError(t, err)
	in := &segmentedOpenAIBody{parts: [][]byte{raw[:17], raw[17:]}}
	frame, err := in.encodeZstd(context.Background())
	require.NoError(t, err)
	require.Greater(t, len(frame.parts), 2)
	require.Nil(t, frame.source)
	for _, part := range frame.parts {
		require.LessOrEqual(t, cap(part), 128<<10)
	}
	replay := frame.reader()
	other := &segmentedOpenAIBody{parts: [][]byte{make([]byte, len(raw))}}
	_, err = other.encodeZstd(context.Background())
	require.NoError(t, err)
	got, err := io.ReadAll(replay)
	require.NoError(t, err)
	require.Equal(t, frame.size(), int64(len(got)))
	require.True(t, bytes.Equal(raw, decodeZstd(t, got)))
}

func TestSegmentedResponsesBudgetAndOutputBoundary(t *testing.T) {
	old := runtimeExtensions.Swap(nil)
	t.Cleanup(func() { runtimeExtensions.Store(old) })
	publishExtensionUpdates(map[string]string{extSegmentedJSON: "true"})
	body := segmentedTextFixture(segmentMinBytes)
	u := &openAIResetRetryUpstream{responses: []*http.Response{
		openAIResetRetryStreamResponse("partial", &openAIStreamReadThenErrorCloser{
			reader: strings.NewReader("data: {\"type\":\"response.output_text.delta\",\"delta\":\"visible\"}\n\n"),
			err:    syscall.ECONNRESET,
		}),
	}}
	c, rec, _, svc := newOpenAIResetRetryForward(t, u, nil)
	ctx, release := httputil.WithRequestBodyMemoryBudget(c.Request.Context(), httputil.NewBodyMemoryBudget(1<<20))
	defer release()
	_, err := svc.Forward(ctx, c, newOpenAIResetRetryAccount(), body)
	require.ErrorIs(t, err, httputil.ErrRequestBodyMemoryBudget)
	require.Empty(t, u.requests)

	c, rec, _, svc = newOpenAIResetRetryForward(t, u, nil)
	commits := 0
	_, err = svc.ForwardWithStreamCommit(c.Request.Context(), c, newOpenAIResetRetryAccount(), body, func() { commits++ })
	require.Error(t, err)
	require.Equal(t, 1, commits)
	require.Len(t, u.requests, 1)
	require.Contains(t, rec.Body.String(), "visible")
}

func TestSegmentedResponsesComplexHistoryUsesOriginalPath(t *testing.T) {
	old := runtimeExtensions.Swap(nil)
	t.Cleanup(func() { runtimeExtensions.Store(old) })
	publishExtensionUpdates(map[string]string{extSegmentedJSON: "true", extSegmentedZstd: "true"})
	for _, item := range []string{
		`{"role":"system","content":"preserve this"}`,
		`{"type":"function_call","call_id":"call_a","name":"search","arguments":"{}"},{"type":"function_call_output","call_id":"call_a","output":"ok"}`,
		`{"type":"compaction","encrypted_content":"opaque"}`,
		`{"type":"compaction_trigger"}`,
		`{"type":"web_search_call","id":"ws_1"}`,
		`{"role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,AA=="}]}`,
	} {
		wire := bytes.Replace(segmentedTextFixture(segmentMinBytes), []byte(`"input":[`), []byte(`"input":[`+item+`,`), 1)
		decoded, err := decodeOpenAIHTTPHistory(wire)
		require.NoError(t, err)
		require.False(t, plainResponsesText(decoded), item)
	}
}
