//go:build unit && goexperiment.jsonv2

package service

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const segmentToolDecl = `"tools":[{"type":"function","name":"read_file","parameters":{"type":"object","properties":{"line":{"type":"integer","minimum":9007199254740993}}},"strict":false}],"parallel_tool_calls":true,"tool_choice":"auto",`

func toolSegmentFixture(size int) string {
	return `{"model":"gpt-5.1","stream":true,` + segmentToolDecl + `"input":[` +
		`{"role":"user","content":"read"},{"type":"function_call","name":"read_file","call_id":"fc_a","arguments":"{\"line\":1}"},` +
		`{"type":"function_call_output","call_id":"fc_a","output":"a"},{"role":"assistant","content":"ok"},{"role":"user","content":"more"},` +
		`{"type":"function_call","name":"read_file","call_id":"fc_b","arguments":"{}"},{"type":"function_call","name":"read_file","call_id":"fc_c","arguments":"{}"},` +
		`{"type":"function_call_output","call_id":"fc_c","output":"ok"},{"type":"function_call_output","output":"` +
		strings.Repeat(`{\"path\":\"C:\\src\\main.go\",\"data\":\"\u4e2d\ud83c\udf10\"}\n`, size/60+1) + `","call_id":"fc_b"}]}`
}

func TestSegmentedToolsDifferential(t *testing.T) {
	old := runtimeExtensions.Swap(nil)
	t.Cleanup(func() { runtimeExtensions.Store(old) })
	run := func(t *testing.T, raw []byte, enabled, zipped, eligible, cli, lateEdit bool) []byte {
		t.Helper()
		publishExtensionUpdates(map[string]string{
			extRustCore:   strconv.FormatBool(enabled),
			extToolMemory: strconv.FormatBool(enabled), extSegmentedJSON: strconv.FormatBool(!zipped),
			extSegmentedZstd: strconv.FormatBool(zipped),
		})
		up := &segmentProbeUpstream{openAIResetRetryUpstream: &openAIResetRetryUpstream{
			responses: []*http.Response{openAIResetRetryStreamResponse("ok", io.NopCloser(strings.NewReader(openAIResetRetryCompletedStream)))},
		}}
		budget := httputil.NewBodyMemoryBudget(64 << 20)
		peer, releasePeer := httputil.WithRequestBodyMemoryBudget(context.Background(), budget)
		defer releasePeer()
		require.NoError(t, httputil.ReserveRequestBodyMemory(peer, int64(len(raw))))
		ctx, release := httputil.WithRequestBodyMemoryBudget(context.Background(), budget)
		defer release()
		c, _, _, svc := newOpenAIResetRetryForward(t, up, ctx)
		if cli {
			c.Request.Header.Set("User-Agent", "codex_cli_rs/0.144.1")
			c.Request.Header.Set("originator", "codex_cli_rs")
		}
		a := newOpenAIResetRetryAccount()
		a.Extra = map[string]any{"codex_request_compression": zipped}
		if lateEdit {
			a.Extra["openai_device_id"] = "local-test-device"
		}
		var fields *OpenAIResponsesIngress
		if enabled {
			MarkOpenAIRequestBodyJSONValidated(c)
			parsed := ParseOpenAIResponsesIngress(raw)
			fields = &parsed
		}
		result, err := svc.ForwardWithIngress(c.Request.Context(), c, a, raw, nil, fields)
		require.NoError(t, err)
		require.Equal(t, 5, result.Usage.InputTokens)
		require.Len(t, up.bodies, 1)
		require.Equal(t, []bool{enabled && eligible}, up.segmented)
		out := up.bodies[0]
		if zipped {
			require.Equal(t, "zstd", up.requests[0].Header.Get("Content-Encoding"))
			out = decodeZstd(t, out)
		}
		require.Equal(t, "model="+gjson.GetBytes(out, "model").String(), up.requests[0].Header.Get(openAICodexRoutingHintHeader))
		return out
	}
	base := toolSegmentFixture(segmentMinBytes)
	for _, tc := range []struct {
		name, from, to string
		hit            bool
	}{
		{"parallel", "", "", true},
		{"cacheable developer prefix", `"model":"gpt-5.1"`, `"model":"gpt-6.3-astra"`, true},
		{"cacheable developer prefix zstd", `"model":"gpt-5.1"`, `"model":"gpt-6.2-sol","store":false`, true},
		{"cacheable developer prefix canonical zstd", `"model":"gpt-5.1"`, `"model":"gpt-6.3-astra","instructions":""`, true},
		{"cacheable late account edit", `"model":"gpt-5.1"`, `"model":"gpt-6.2-sol"`, false},
		{"cacheable explicit instructions", `"model":"gpt-5.1"`, `"model":"gpt-6.2-sol","instructions":"keep"`, true},
		{"native escaped output", `\u4e2d\ud83c\udf10`, `abcdef012345678901`, true},
		{"escaped chat", `"role":"user","content":"read"`, `"type":"message","role":"user","content":[{"type":"input_text","text":"` + strings.Repeat(`a\n\u4e2d`, 1024) + `"}]`, true},
		{"late account edit", `"content":"ok"`, `"content":"` + strings.Repeat(`\n\"\\\u4e2d`, 1024) + `"`, false},
		{"system promotion", `"role":"user","content":"read"`, `"role":"system","content":"` + strings.Repeat(`a\n\u4e2d`, 1024) + `"`, false},
		{"cli parallel", "", "", true},
		{"cli zstd", "", "", true},
		{"declaration", "", "", true},
		{"no declarations", segmentToolDecl, "", true},
		{"legacy history only", "", "", false},
		{"tools last", "", "", true},
		{"explicit store", `"stream":true`, `"stream":true,"store":true`, true},
		{"model only", `"stream":true`, `"stream":true,"instructions":"already set","store":false`, true},
		{"unchanged body", `"model":"gpt-5.1"`, `"model":"gpt-5.4","instructions":"already set","store":false`, false},
		{"object tool choice", `"tool_choice":"auto"`, `"tool_choice":{"type":"function","name":"read_file"}`, false},
		{"unpaired", `"call_id":"fc_b"}`, `"call_id":"fc_c"}`, false},
		{"out of order", `"input":[`, `"input":[{"type":"function_call_output","call_id":"fc_a","output":"early"},`, false},
		{"array output", `"output":"ok"`, `"output":[{"type":"input_text","text":"ok"}]`, false},
		{"duplicate schema key", `"type":"integer"`, `"type":"string","type":"integer"`, false},
		{"unknown tool", `"name":"read_file","call_id":"fc_c"`, `"name":"unknown","call_id":"fc_c"`, false},
		{"spaces", `"input":[`, `"input" :  [ `, true},
		{"legacy id", `"fc_a"`, `"call_a"`, false},
		{"orphan", `"call_id":"fc_b"}`, `"call_id":"fc_missing"}`, false},
		{"duplicate id", `"fc_c"`, `"fc_a"`, false},
		{"name conversion", `"read_file"`, `"python"`, false},
		{"nonstring arguments", `"arguments":"{}"`, `"arguments":{}`, false},
		{"invalid arguments", `"arguments":"{}"`, `"arguments":"["`, false},
		{"schema repair", `"parameters":{"type":"object"`, `"parameters":{"type":null`, false},
		{"nested function", segmentToolDecl, `"tools":[{"type":"function","function":{"name":"read_file","parameters":{"type":"object"}}}],`, false},
		{"custom", segmentToolDecl, `"tools":[{"type":"custom","name":"freeform"}],`, false},
		{"MCP", segmentToolDecl, `"tools":[{"type":"mcp","server_label":"local"}],`, false},
		{"web search", segmentToolDecl, `"tools":[{"type":"web_search"}],`, false},
		{"web history", `"input":[`, `"input":[{"type":"web_search_call","id":"ws_1","action":{"type":"search","query":"local"}},`, false},
		{"compaction", `"input":[`, `"input":[{"type":"compaction","encrypted_content":"opaque"},`, false},
		{"trigger", `"input":[`, `"input":[{"type":"compaction_trigger"},`, false},
		{"image", `"input":[`, `"input":[{"role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,AA=="}]},`, false},
		{"duplicate key", `"stream":true`, `"stream":true,"stream":true`, false},
		{"large envelope", `"strict":false`, `"description":"` + strings.Repeat("a", segmentMaxEnvelope) + `"`, false},
		{"envelope grows", "", "", false},
		{"window fallback zstd", "", "", false},
		{"zstd", "", "", true},
		{"legacy zstd", `"fc_a"`, `"call_a"`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := base
			zipped := strings.HasSuffix(tc.name, "zstd")
			if zipped {
				fixture = toolSegmentFixture(segmentZstdWindow)
			}
			switch tc.name {
			case "declaration":
				fixture = strings.Replace(string(segmentedTextFixture(segmentMinBytes)), `"input":`, segmentToolDecl+`"input":`, 1)
			case "cacheable developer prefix zstd", "cacheable developer prefix canonical zstd":
				fixture = strings.ReplaceAll(fixture, `\u4e2d\ud83c\udf10`, `null<>abcdefghijkl`)
			case "legacy history only":
				fixture = strings.ReplaceAll(strings.Replace(fixture, segmentToolDecl, "", 1), `"fc_a"`, `"call_a"`)
			case "tools last":
				fixture = strings.TrimSuffix(strings.Replace(fixture, segmentToolDecl, "", 1), "}") + "," + strings.TrimSuffix(segmentToolDecl, ",") + "}"
			case "envelope grows":
				const description = `"description":"",`
				padding := segmentMaxEnvelope - (len(fixture) - len(gjson.Get(fixture, "input").Raw)) - len(description)
				fixture = strings.Replace(fixture, `"strict":`, `"description":"`+strings.Repeat("d", padding)+`","strict":`, 1)
				v := newOpenAIRequestView([]byte(fixture))
				v.MarkPatchSet("store", false)
				require.True(t, v.segmentEditsAllowed())
				require.Nil(t, v.segmentBody())
				require.True(t, v.HasPatches())
			case "window fallback zstd":
				// The input qualifies, but replacing a long invalid store value
				// with false brings the final frame below the streaming window.
				fixture = strings.Replace(fixture, `"stream":true`, `"stream":true,"instructions":"keep","store":"`+strings.Repeat("x", 128)+`"`, 1)
				start := strings.LastIndex(fixture, `"output":"`) + len(`"output":"`)
				end := strings.LastIndex(fixture, `","call_id":"fc_b"`)
				fixture = fixture[:start] + strings.Repeat("x", segmentZstdWindow-start-len(fixture[end:])) + fixture[end:]
				require.Equal(t, segmentZstdWindow, len(fixture))
				v := newOpenAIRequestView([]byte(fixture))
				v.MarkPatchSet("store", false)
				seg := v.segmentBody()
				require.NotNil(t, seg)
				_, err := seg.encodeZstd(context.Background())
				require.Error(t, err)
			}
			if tc.from != "" {
				require.True(t, strings.Contains(fixture, tc.from))
				fixture = strings.ReplaceAll(fixture, tc.from, tc.to)
			}
			raw := []byte(fixture)
			cli := strings.HasPrefix(tc.name, "cli ")
			late := strings.HasSuffix(tc.name, "late account edit")
			want := run(t, raw, false, zipped, false, cli, late)
			got := run(t, raw, true, zipped, tc.hit, cli, late)
			require.True(t, bytes.Equal(want, got), "wire differs, legacy=%d optimized=%d", len(want), len(got))
			if strings.HasPrefix(tc.name, "cacheable developer prefix") {
				require.Equal(t, "developer", gjson.GetBytes(got, "input.0.role").String())
				require.Empty(t, gjson.GetBytes(got, "instructions").String())
				require.Equal(t, gjson.GetBytes(raw, "input.#").Int()+1, gjson.GetBytes(got, "input.#").Int())
				require.Equal(t, gjson.GetBytes(raw, "input.8.output").String(), gjson.GetBytes(got, "input.9.output").String())
				require.Equal(t, "9007199254740993", gjson.GetBytes(got, "tools.0.parameters.properties.line.minimum").Raw)
			} else if tc.hit {
				for _, key := range []string{"input", "tools"} {
					require.True(t, gjson.GetBytes(raw, key).Raw == gjson.GetBytes(got, key).Raw, "%s changed", key)
				}
			}
			if tc.name == "unchanged body" {
				require.True(t, bytes.Equal(raw, got))
			}
			require.True(t, string(raw) == fixture)
		})
	}
}

func TestSegmentedHistoryStrictDecode(t *testing.T) {
	text := strings.Repeat(`\u4e2d\ud83c\udf10\"\\\n`, 3100)
	for _, input := range []string{
		`{"role":"user","content":"` + text + `"}`,
		`{"role":"assistant","content":[{"type":"output_text","te\u0078t":"` + text + `"}]}`,
		`{"role":"developer","content":"` + text + `"}`,
		`{"role":"user","content":{"0":{"text":"` + text + `"}}}`,
		`{"type":"function_call","name":"run","call_id":"fc_a","arguments":"{\"arg\":\"` + text + `\"}"}`,
		`{"type":"custom_tool_call_output","call_id":"other","output":"` + text + `"}`,
		`{"role":"user","content":"` + text + `","metadata":[-0,1.50e+34,9007199254740993,null]}`,
	} {
		raw := []byte(`{"model":"test","input":[` + input + `]}`)
		want, err := decodeOpenAIHTTPHistory(raw)
		require.NoError(t, err)
		got, eligible := decodeOpenAISegmentCandidate(raw, true)
		require.Equal(t, plainResponsesText(want) || plainResponsesTools(want), eligible)
		if eligible {
			_, err = marshalOpenAIUpstreamJSON(got)
			require.ErrorContains(t, err, "unresolved segmented history text")
			require.NoError(t, materializeHistoryText(got))
		}
		require.Equal(t, want, got)
		if !eligible {
			withoutTools, hit := decodeOpenAISegmentCandidate(raw, false)
			require.False(t, hit)
			require.Equal(t, want, withoutTools)
		}
	}
	for _, s := range []string{
		`{"input":[],"in\u0070ut":[]}`,
		`{"input":[{"role":"user","content":"first","content":"last"}]}`,
		`{"input":[{"role":"user","content":"` + text + `\ud800"}]}`,
		`{"input":[{"role":"user","content":"` + text + "\xff" + `"}]}`,
		`{"input":[{"role":"user","content":"` + text + `"}]} null`,
		`{"input":[{"role":"user","content":"` + text + `"}`,
	} {
		raw := []byte(s)
		require.False(t, canReuseOpenAIJSONWire(raw))
		got, eligible := decodeOpenAISegmentCandidate(raw, true)
		require.False(t, eligible)
		require.Nil(t, got)
	}
}

func TestSegmentedToolsBorrowAndDecode(t *testing.T) {
	raw := []byte(toolSegmentFixture(segmentZstdWindow))
	want, err := decodeOpenAIHTTPHistory(raw)
	require.NoError(t, err)
	got, eligible := decodeOpenAISegmentCandidate(raw, true)
	require.True(t, eligible)
	borrowed := got["input"].([]any)[8].(map[string]any)["output"].(borrowedHistoryText)
	require.Same(t, &raw[bytes.LastIndex(raw, []byte(`"output":`))+len(`"output":`)], &borrowed.quoted[0])
	require.NoError(t, materializeHistoryText(got))
	require.Equal(t, want, got)
	view := newOpenAIRequestView(raw)
	view.MarkPatchSet("store", false)
	b := view.segmentBody()
	require.NotNil(t, b)
	for _, value := range []gjson.Result{view.Input, view.toolsRaw} {
		found := false
		for _, part := range b.parts {
			found = found || len(part) == len(value.Raw) && &part[0] == &raw[value.Index]
		}
		require.True(t, found)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	require.Greater(t, b.size(), int64(segmentZstdWindow))
	_, err = b.encodeZstd(ctx)
	require.ErrorIs(t, err, context.Canceled)
	req := newCodexUpstreamTestRequest(t, chatgptCodexURL, raw).WithContext(ctx)
	bindLargeOpenAIUpload(req, raw)
	require.True(t, b.bind(req))
	require.ErrorIs(t, applyCodexRequestCompression(req, codexCompressionEnabledAccount()), context.Canceled)
	require.Empty(t, req.Header.Get("Content-Encoding"))
	require.NoError(t, req.Body.Close())
}

func TestSegmentedToolsIndependentSwitchAndBudget(t *testing.T) {
	old := runtimeExtensions.Swap(nil)
	t.Cleanup(func() { runtimeExtensions.Store(old) })
	body := []byte(toolSegmentFixture(segmentMinBytes))
	for _, tc := range []struct {
		tool, json, shared, hit, reject bool
	}{
		{false, false, true, false, false}, {false, true, true, false, false},
		{true, false, true, false, false}, {true, true, true, true, false},
		{true, true, false, false, false}, {true, true, true, false, true},
	} {
		publishExtensionUpdates(map[string]string{
			extToolMemory: strconv.FormatBool(tc.tool), extSegmentedJSON: strconv.FormatBool(tc.json),
		})
		limit := int64(len(body) * 4)
		if tc.reject {
			limit = int64(len(body) - 1)
		}
		budget := httputil.NewBodyMemoryBudget(limit)
		peer, releasePeer := httputil.WithRequestBodyMemoryBudget(context.Background(), budget)
		if tc.shared {
			require.NoError(t, httputil.ReserveRequestBodyMemory(peer, 1024))
		}
		ctx, release := httputil.WithRequestBodyMemoryBudget(context.Background(), budget)
		up := &segmentProbeUpstream{openAIResetRetryUpstream: &openAIResetRetryUpstream{
			responses: []*http.Response{openAIResetRetryStreamResponse("ok", io.NopCloser(strings.NewReader(openAIResetRetryCompletedStream)))},
		}}
		c, _, _, svc := newOpenAIResetRetryForward(t, up, ctx)
		_, err := svc.Forward(ctx, c, newOpenAIResetRetryAccount(), body)
		release()
		releasePeer()
		_, used := budget.Snapshot()
		require.Zero(t, used)
		if tc.reject {
			require.ErrorIs(t, err, httputil.ErrRequestBodyMemoryBudget)
			require.Empty(t, up.requests)
		} else {
			require.NoError(t, err)
			require.Equal(t, []bool{tc.hit}, up.segmented)
		}
	}
}

func TestSegmentedToolsIDScan(t *testing.T) {
	for _, fields := range []string{
		`"type":"function_call_output","id":"bad","call_id":"fc_1"`,
		`"ty\u0070e":"message","\u0069d":"bad","call\u005fid":null`,
		`"type":"message","id":null,"id":"dup","call_id":""`,
		`"type":"function_call_output","id":"fc_ok","call_id":"fc_1"`,
		`"type":"function_call","id":"bad","type":"message","call_id":"fc_1"`,
	} {
		raw := []byte(`{"input":[{"output":"` + strings.Repeat(`\"id\":\"embedded\"\n`, 5000) + `",` + fields + `}]}`)
		input := parseRawJSONView(raw).Get("input")
		want, changed, err := sanitizeOpenAIResponsesInputIDs(raw, input, false)
		require.NoError(t, err)
		got, edited, err := sanitizeOpenAIResponsesInputIDs(raw, input, true)
		require.NoError(t, err)
		require.Equal(t, changed, edited)
		require.True(t, bytes.Equal(want, got))
	}
}
