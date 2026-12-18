package service

import (
	"bytes"
	"encoding/json"
	"errors"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestOpenAIWSReplayWriteArrayDifferential(t *testing.T) {
	values := []json.RawMessage{
		nil, json.RawMessage(`null`), json.RawMessage(`true`), json.RawMessage(`-0.0100E+12`),
		json.RawMessage(`900719925474099312345`), json.RawMessage(`"a \"quoted\" \\ \u003c \/"`),
		json.RawMessage(" \"\u2028\u2029<>&\" "), json.RawMessage(`{"a":1,"a":2}`),
		json.RawMessage(" { \"nested\" : [false, \"<&>\", null, {}] }\n"),
		json.RawMessage(`{"type":"message","content":"\ud800"}`), {'"', 0xff, '"'},
	}
	long := json.RawMessage(`"` + strings.Repeat("x", 256) + `"`)
	for _, items := range [][]json.RawMessage{
		{}, values, append([]json.RawMessage{long}, values...), {long, {}}, {long, json.RawMessage(" \t\r\n")},
		{long, json.RawMessage(`{"k":`), json.RawMessage(`true}`)},
		{long, values[6], json.RawMessage(`1,2`)}, {long, json.RawMessage(`"\x"`)},
		{json.RawMessage(strings.Repeat("[", 10000) + strings.Repeat("]", 10000))},
	} {
		want, wantErr := json.Marshal(items)
		got, err := marshalOpenAIWSReplayPayload([]byte(`{"input":`), []byte(`}`), items)
		if wantErr == nil {
			require.NoError(t, err)
			require.Equal(t, `{"input":`+string(want)+`}`, string(got))
			continue
		}
		require.Nil(t, got)
		require.EqualError(t, err, wantErr.Error())
		require.IsType(t, wantErr, err)
		var oldSyntax, newSyntax *json.SyntaxError
		if errors.As(wantErr, &oldSyntax) {
			require.ErrorAs(t, err, &newSyntax)
			require.Equal(t, oldSyntax.Offset, newSyntax.Offset)
		}
	}
}

func TestOpenAIWSReplayWriteAllocationBounded(t *testing.T) {
	items := []json.RawMessage{
		json.RawMessage(`{"type":"function_call","call_id":"a","name":"inspect","arguments":"{}"}`),
		json.RawMessage(`{"type":"function_call_output","call_id":"a","output":"` + strings.Repeat("x", 1<<20) + `"}`),
	}
	want, err := json.Marshal(items)
	require.NoError(t, err)
	const runs = 8
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	for range runs {
		got, err := marshalOpenAIWSReplayPayload(nil, nil, items)
		require.NoError(t, err)
		require.True(t, bytes.Equal(want, got))
	}
	runtime.ReadMemStats(&after)
	// Allow encoder headroom and small bookkeeping, but no second array copy.
	require.Less(t, after.TotalAlloc-before.TotalAlloc, uint64(runs*len(want)*3/2))
}
