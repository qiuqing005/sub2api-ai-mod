//go:build unit

package handler

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"syscall"
	"testing"
	"testing/iotest"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/klauspost/compress/zstd"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type responsesReplayRecorder struct {
	service.HTTPUpstream
	mode      string
	accounts  []int64
	wires     [][]byte
	headers   []http.Header
	segmented []bool
	cancel    context.CancelFunc
}

func (r *responsesReplayRecorder) Do(req *http.Request, _ string, accountID int64, _ int) (*http.Response, error) {
	upload, tracked := req.Body.(interface{ SegmentedUpload() bool })
	r.segmented = append(r.segmented, tracked && upload.SegmentedUpload())
	wire, err := io.ReadAll(req.Body)
	_ = req.Body.Close()
	if err != nil || int64(len(wire)) != req.ContentLength || req.GetBody == nil {
		return nil, fmt.Errorf("unreplayable upload: size=%d want=%d err=%v", len(wire), req.ContentLength, err)
	}
	replay, err := req.GetBody()
	if err != nil {
		return nil, err
	}
	again, err := io.ReadAll(replay)
	_ = replay.Close()
	if err != nil || !bytes.Equal(wire, again) {
		return nil, fmt.Errorf("upload replay mismatch: %v", err)
	}
	r.accounts = append(r.accounts, accountID)
	r.wires = append(r.wires, wire)
	r.headers = append(r.headers, req.Header.Clone())
	sse := func(body io.Reader) *http.Response {
		return &http.Response{StatusCode: http.StatusOK, Request: req,
			Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(body)}
	}
	if len(r.accounts) == 1 {
		switch r.mode {
		case "reset":
			return nil, syscall.ECONNRESET
		case "switch":
			return astra403(), nil
		case "cancel":
			r.cancel()
			return nil, syscall.ECONNRESET
		case "partial":
			return sse(io.MultiReader(strings.NewReader("data: {\"type\":\"response.output_text.delta\",\"delta\":\"visible\"}\n\n"),
				iotest.ErrReader(syscall.ECONNRESET))), nil
		case "tool_output":
			return sse(io.MultiReader(strings.NewReader("data: {\"type\":\"response.function_call_arguments.delta\",\"item_id\":\"fc_local\",\"delta\":\"visible\"}\n\n"),
				iotest.ErrReader(syscall.ECONNRESET))), nil
		}
	}
	return sse(strings.NewReader("data: {\"type\":\"response.output_text.delta\",\"delta\":\"ok\"}\n\n" +
		"data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_ok\",\"status\":\"completed\",\"usage\":{\"input_tokens\":5,\"output_tokens\":2}}}\n\n")), nil
}

func TestResponsesToolStreamLifecycle(t *testing.T) {
	settings := service.NewSettingService(&contentModerationHandlerSettingRepo{}, &config.Config{})
	prev, err := settings.GetExtensionFlags(context.Background())
	require.NoError(t, err)
	set := func(flags service.ExtensionFlags) {
		require.NoError(t, settings.UpdateSettings(context.Background(), &service.SystemSettings{ExtensionFlags: flags}))
	}
	defer set(prev)
	set(service.ExtensionFlags{"responses_segmented_json_enabled": true, "responses_segmented_zstd_enabled": true,
		"smart_resources_enabled": true, "rust_core_enabled": true,
		"responses_tool_memory_enabled": true, "stream_body_disk_enabled": true, "stream_body_zstd_enabled": true})
	dec, err := zstd.NewReader(nil, zstd.WithDecoderConcurrency(1))
	require.NoError(t, err)
	defer dec.Close()
	output := strings.Repeat(`{\"line\":\"text \\path\"}\n`, 340000)
	raw := `{"model":"gpt-5.1","stream":true,"tools":[{"type":"function","name":"read_file","parameters":{"type":"object"}}],` +
		`"input":[{"role":"user","content":"read"},{"type":"function_call","call_id":"fc_a","name":"read_file","arguments":"{}"},` +
		`{"type":"function_call_output","call_id":"fc_a","output":"` + output + `"}]}`
	for _, mode := range []string{"reset", "switch", "cancel", "partial", "tool_output"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			budget := httputil.NewBodyMemoryBudget(128 << 20)
			ctx, release := httputil.WithRequestBodyMemoryBudget(ctx, budget)
			defer release()
			recorder := &responsesReplayRecorder{mode: mode, cancel: cancel}
			models := map[int64]string{1: "gpt-5.4", 2: "gpt-6.1-sol"}
			h := newResponsesTestHandlerWithAccounts(t, recorder, func(accounts []service.Account) {
				for i := range accounts {
					a := &accounts[i]
					a.Credentials["model_mapping"] = map[string]any{"gpt-5.1": models[a.ID]}
					a.Extra = map[string]any{"codex_request_compression": a.ID == 1}
				}
			})
			c, w := newOpenAIResponsesFailoverTestContext(t, ctx)
			var payload bytes.Buffer
			if mode == "switch" {
				z, err := zstd.NewWriter(&payload, zstd.WithEncoderConcurrency(1))
				require.NoError(t, err)
				_, err = io.WriteString(z, raw)
				require.NoError(t, err)
				require.NoError(t, z.Close())
				c.Request.Header.Set("Content-Encoding", "zstd")
			} else {
				z := gzip.NewWriter(&payload)
				_, err := io.WriteString(z, raw)
				require.NoError(t, err)
				require.NoError(t, z.Close())
				c.Request.Header.Set("Content-Encoding", "gzip")
			}
			c.Request.ContentLength = int64(payload.Len())
			c.Request.Body = io.NopCloser(&payload)
			h.Responses(c)
			release()
			_, used := budget.Snapshot()
			require.Zero(t, used)
			completed := strings.Count(w.Body.String(), `"type":"response.completed"`)
			switch mode {
			case "reset":
				require.Equal(t, []int64{1, 1}, recorder.accounts)
				require.True(t, bytes.Equal(recorder.wires[0], recorder.wires[1]))
				require.Equal(t, 1, completed)
			case "switch":
				require.Equal(t, []int64{1, 2}, recorder.accounts)
				require.Equal(t, 1, completed)
			default:
				require.Equal(t, []int64{1}, recorder.accounts)
				require.Zero(t, completed)
				if mode != "cancel" {
					require.Contains(t, w.Body.String(), "visible")
				}
			}
			for i, wire := range recorder.wires {
				require.True(t, recorder.segmented[i])
				id := recorder.accounts[i]
				if id == 1 {
					require.Equal(t, "zstd", recorder.headers[i].Get("Content-Encoding"))
					wire, err = dec.DecodeAll(wire, nil)
					require.NoError(t, err)
				} else {
					require.Empty(t, recorder.headers[i].Get("Content-Encoding"))
				}
				require.Equal(t, models[id], gjson.GetBytes(wire, "model").Str)
				require.True(t, gjson.GetBytes(wire, "input").Raw == gjson.Get(raw, "input").Raw)
				require.Equal(t, gjson.Get(raw, "tools").Raw, gjson.GetBytes(wire, "tools").Raw)
			}
		})
	}
}

func TestResponsesLargeStreamLifecycle(t *testing.T) {
	settings := service.NewSettingService(&contentModerationHandlerSettingRepo{}, &config.Config{})
	previous, err := settings.GetExtensionFlags(context.Background())
	require.NoError(t, err)
	write := func(flags service.ExtensionFlags) {
		require.NoError(t, settings.UpdateSettings(context.Background(), &service.SystemSettings{ExtensionFlags: flags}))
	}
	t.Cleanup(func() { write(previous) })
	if os.Getenv("SUB2API_MATRIX") != "before" {
		write(service.ExtensionFlags{"responses_segmented_json_enabled": true, "responses_segmented_zstd_enabled": true,
			"stream_body_zstd_enabled": true, "stream_body_disk_enabled": true})
	}
	dec, err := zstd.NewReader(nil, zstd.WithDecoderConcurrency(1))
	require.NoError(t, err)
	defer dec.Close()
	for _, tc := range []struct {
		mode          string
		tools, zipped bool
		ingress       string
	}{
		{"reset", false, false, ""}, {"reset", true, false, ""}, {"reset", false, true, ""},
		{"switch", false, true, ""}, {"switch", true, false, ""}, {"cancel", false, false, ""}, {"partial", false, false, ""},
		{"switch", false, true, "zstd"}, {"reset", true, true, "gzip"}, {"reset", false, true, "zstd"},
		{"partial", false, true, "gzip"}, {"tool_output", true, true, "zstd"},
	} {
		t.Run(fmt.Sprintf("%s/tools=%t/zstd=%t/in=%s", tc.mode, tc.tools, tc.zipped, tc.ingress), func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			ctx, release := httputil.WithRequestBodyMemoryBudget(ctx, httputil.NewBodyMemoryBudget(64<<20))
			defer release()
			up := &responsesReplayRecorder{mode: tc.mode, cancel: cancel}
			models := map[int64]string{1: "gpt-5.4", 2: "gpt-6.1-sol"}
			h := newResponsesTestHandlerWithAccounts(t, up, func(accounts []service.Account) {
				for i := range accounts {
					accounts[i].Credentials["model_mapping"] = map[string]any{"gpt-5.1": models[accounts[i].ID]}
					accounts[i].Extra = map[string]any{"codex_request_compression": tc.zipped && accounts[i].ID == 1}
				}
			})
			payload := `{"model":"gpt-5.1","stream":true,"input":[{"role":"user","content":"one"},{"role":"assistant","content":"two"},{"role":"user","content":"` + strings.Repeat("last", 2<<20) + `"}`
			if tc.tools {
				payload += `,{"type":"function_call","name":"local","call_id":"call_a","arguments":"{\"a\":1}"},{"type":"function_call_output","call_id":"call_a","output":"result"}`
			}
			payload += `]}`
			c, rec := newOpenAIResponsesFailoverTestContext(t, ctx)
			c.Request.Body = io.NopCloser(strings.NewReader(payload))
			c.Request.ContentLength = int64(len(payload))
			if tc.ingress != "" {
				var wire []byte
				if tc.ingress == "gzip" {
					var buf bytes.Buffer
					w := gzip.NewWriter(&buf)
					_, err := io.WriteString(w, payload)
					require.NoError(t, err)
					require.NoError(t, w.Close())
					wire = buf.Bytes()
				} else {
					enc, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1))
					require.NoError(t, err)
					wire = enc.EncodeAll([]byte(payload), nil)
					require.NoError(t, enc.Close())
				}
				c.Request.Header.Set("Content-Encoding", tc.ingress)
				c.Request.Body = io.NopCloser(bytes.NewReader(wire))
				c.Request.ContentLength = int64(len(wire))
			}
			h.Responses(c)
			require.NotNil(t, httputil.RequestBodyReadMillis(c.Request))
			switch tc.mode {
			case "reset":
				require.Equal(t, []int64{1, 1}, up.accounts)
				require.True(t, bytes.Equal(up.wires[0], up.wires[1]))
			case "switch":
				require.Equal(t, []int64{1, 2}, up.accounts, "response %d: %.240s", rec.Code, rec.Body.String())
			case "partial", "tool_output", "cancel":
				require.Equal(t, []int64{1}, up.accounts)
				require.NotContains(t, rec.Body.String(), "response.completed")
				if tc.mode != "cancel" {
					require.Contains(t, rec.Body.String(), "visible")
				}
				return
			}
			require.Equal(t, http.StatusOK, rec.Code)
			require.Equal(t, 1, strings.Count(rec.Body.String(), `"type":"response.completed"`))
			for i, data := range up.wires {
				id := up.accounts[i]
				if tc.zipped && id == 1 {
					require.Equal(t, "zstd", up.headers[i].Get("Content-Encoding"))
					plain, err := dec.DecodeAll(data, nil)
					require.NoError(t, err)
					data = plain
				} else {
					require.Empty(t, up.headers[i].Get("Content-Encoding"))
				}
				require.Equal(t, models[id], gjson.GetBytes(data, "model").Str)
				require.Equal(t, "model="+models[id], up.headers[i].Get("X-Codex-Routing-Hint"))
				require.Equal(t, gjson.False, gjson.GetBytes(data, "store").Type)
				require.Equal(t, "two", gjson.GetBytes(data, "input.1.content").Str)
				require.True(t, gjson.GetBytes(data, "input.2.content").Str == gjson.Get(payload, "input.2.content").Str)
				if tc.tools {
					require.Equal(t, `{"a":1}`, gjson.GetBytes(data, "input.3.arguments").Str)
					require.Equal(t, "result", gjson.GetBytes(data, "input.4.output").Str)
					require.Equal(t, gjson.GetBytes(data, "input.3.call_id").Str, gjson.GetBytes(data, "input.4.call_id").Str)
				}
			}
		})
	}
}
