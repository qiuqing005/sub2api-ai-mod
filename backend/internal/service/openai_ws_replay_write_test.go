package service

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// Keep the original two-step writer as the differential and benchmark baseline.
func legacyOpenAIWSReplayWrite(payload []byte, items []json.RawMessage, exists bool) ([]byte, error) {
	if !exists {
		return payload, nil
	}
	if items == nil {
		items = []json.RawMessage{}
	}
	raw, err := json.Marshal(items)
	if err != nil {
		return nil, err
	}
	return sjson.SetRawBytes(payload, "input", raw)
}

func TestOpenAIWSReplayWriteDifferential(t *testing.T) {
	payloads := []string{
		`{"input":[],"model":"m"}`, `  {"meta":{"input":0}, "input" : "old" }  `,
		`{"input":null}`, `{"input":false}`, `{"input":-1.0e+02}`, `{"input":{"x":[]}}`,
		`{"in\u0070ut":["first"],"input":["second"]}`, `{"Input":[1]}`,
		` { "model":"m", "metadata":{"input":1} } `, `{ }`, ``, `null`, `[]`, `{"input":`,
	}
	for _, payload := range payloads {
		t.Run(payload, func(t *testing.T) {
			for _, items := range [][]json.RawMessage{
				nil, {}, {nil, json.RawMessage(`{"text":"a & b"}`)}, {json.RawMessage(`1,2`)},
			} {
				body := []byte(payload)
				want, wantErr := legacyOpenAIWSReplayWrite(body, items, true)
				got, err := setOpenAIWSPayloadInputSequence(body, items, true)
				require.Equal(t, want, got)
				require.Equal(t, payload, string(body))
				if wantErr == nil {
					require.NoError(t, err)
					continue
				}
				require.EqualError(t, err, wantErr.Error())
				require.IsType(t, wantErr, err)
			}
		})
	}
}

func TestOpenAIWSReplayWriteOwnershipAndBoundaries(t *testing.T) {
	body := []byte(`{"model":"m","previous_response_id":"resp_1","input":[{"type":"function_call_output","call_id":"a","output":"<ok>"}]}`)
	history := []json.RawMessage{
		json.RawMessage(`{"type":"message","role":"user","content":"earlier"}`),
		json.RawMessage(`{"type":"function_call","call_id":"a","name":"inspect","arguments":"{}"}`),
		json.RawMessage(`{"type":"function_call","call_id":"unpaired"}`),
	}
	original := bytes.Clone(body)
	noChange, err := setOpenAIWSPayloadInputSequence(body, []json.RawMessage{{}}, false)
	require.NoError(t, err)
	require.Same(t, &body[0], &noChange[0])

	merged, exists, err := buildOpenAIWSReplayInputSequence(history, true, body, true)
	require.NoError(t, err)
	require.True(t, exists)
	require.Len(t, merged, 3)
	require.True(t, openAIWSRawItemsHaveToolCallContextForOutputs(merged))
	want, err := legacyOpenAIWSReplayWrite(body, merged, exists)
	require.NoError(t, err)
	got, err := setOpenAIWSPayloadInputSequence(body, merged, exists)
	require.NoError(t, err)
	require.Equal(t, want, got)
	require.NotContains(t, string(got), "unpaired")

	// A fresh turn and the separate failover sequence must not inherit the
	// primary replay's matching call just because the payload is the same.
	fresh, exists, err := buildOpenAIWSReplayInputSequence(history, true, body, false)
	require.NoError(t, err)
	require.Len(t, fresh, 1)
	retry, safe, err := buildOpenAIWSCurrentTurnRetryPayload(body, fresh, exists, "")
	require.NoError(t, err)
	require.False(t, safe)
	require.Nil(t, retry)
	require.Equal(t, want, got)
	clear(got)
	require.Equal(t, original, body)
	require.Equal(t, "earlier", gjson.GetBytes(history[0], "content").String())
	require.Equal(t, "a", gjson.GetBytes(history[1], "call_id").String())
	require.Equal(t, "<ok>", gjson.GetBytes(merged[2], "output").String())
}

func BenchmarkOpenAIWSReplayWrite(b *testing.B) {
	delta := []byte(`{"type":"response.create","model":"m","input":[{"role":"user","content":"next"}],"stream":true}`)
	tool := json.RawMessage(`{"type":"function_call_output","call_id":"a","output":"` + strings.Repeat("x", 4<<20) + `"}`)
	call := json.RawMessage(`{"type":"function_call","call_id":"a","name":"inspect","arguments":"{}"}`)
	for _, tc := range []struct {
		name    string
		payload []byte
		extra   []json.RawMessage
	}{
		{"Small", delta, []json.RawMessage{call}},
		{"History1MiB", delta, []json.RawMessage{json.RawMessage(`"` + strings.Repeat("x", 1<<20) + `"`)}},
		{"Tool4MiB", delta, []json.RawMessage{call, tool}},
		{"MissingInput4MiB", []byte(`{"model":"m","previous_response_id":"resp_1"}`), []json.RawMessage{call, tool}},
		{"FullResend", buildReplayTurnPayload(128, 8<<10), nil},
		{"EscapedTool", delta, []json.RawMessage{call, json.RawMessage(`{"type":"function_call_output","call_id":"a","output":"` + strings.Repeat("text <a>& ", 1<<16) + `"}`)}},
	} {
		items, _, err := openAIWSExtractNormalizedInputSequence(tc.payload)
		require.NoError(b, err)
		items = combineOpenAIWSReplayItems(tc.extra, items)
		want, err := legacyOpenAIWSReplayWrite(tc.payload, items, true)
		require.NoError(b, err)
		got, err := setOpenAIWSPayloadInputSequence(tc.payload, items, true)
		require.NoError(b, err)
		require.True(b, bytes.Equal(want, got))
		size := len(want)
		for _, impl := range []struct {
			name  string
			write func([]byte, []json.RawMessage, bool) ([]byte, error)
		}{
			{"Before", legacyOpenAIWSReplayWrite},
			{"After", setOpenAIWSPayloadInputSequence},
		} {
			b.Run(tc.name+"/"+impl.name, func(b *testing.B) {
				b.ReportAllocs()
				b.SetBytes(int64(size))
				for b.Loop() {
					out, err := impl.write(tc.payload, items, true)
					if err != nil || len(out) != size {
						b.Fatalf("size=%d err=%v", len(out), err)
					}
				}
			})
		}
	}
}
