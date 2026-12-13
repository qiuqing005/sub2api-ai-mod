package apicompat

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestFractionalTimestampBounds(t *testing.T) {
	for _, raw := range []string{`9223372036854775808`, `9223372036854775808.0`, `-9223372036854775809`, `1e100`, `"1791000000"`, `[]`} {
		var value unixSeconds
		require.Error(t, json.Unmarshal([]byte(raw), &value), raw)
	}
	for _, tc := range []struct {
		raw  string
		want int64
	}{
		{`1791000000.75`, 1791000000},
		{`1.791e9`, 1791000000},
		{`9223372036854775807`, 9223372036854775807},
		{`-9223372036854775808`, -9223372036854775808},
		{`0`, 0},
	} {
		var value unixSeconds
		require.NoError(t, json.Unmarshal([]byte(tc.raw), &value))
		require.EqualValues(t, tc.want, value)
		encoded, err := json.Marshal(value)
		require.NoError(t, err)
		var roundTrip int64
		require.NoError(t, json.Unmarshal(encoded, &roundTrip))
		require.Equal(t, tc.want, roundTrip)
	}
}

func TestResponsesLocalShellWireRoundTripAndInvalidArguments(t *testing.T) {
	item := ResponsesOutput{Type: "local_shell_call", ID: "lsc_1", CallID: "call_1", Status: "completed", Arguments: `{"command":["pwd"],"timeout_ms":1000}`}
	wire, err := json.Marshal(item)
	require.NoError(t, err)
	var decoded ResponsesOutput
	require.NoError(t, json.Unmarshal(wire, &decoded))
	require.Equal(t, item.ID, decoded.ID)
	require.Equal(t, item.CallID, decoded.CallID)
	require.Equal(t, item.Status, decoded.Status)
	require.JSONEq(t, `{"type":"exec","command":["pwd"],"timeout_ms":1000}`, decoded.Arguments)
	for _, invalid := range []string{`pwd`, `["pwd"]`, `null`, `{"command":`} {
		item.Arguments = invalid
		_, err = json.Marshal(item)
		require.Error(t, err)
		_, err = json.Marshal(ResponsesStreamEvent{Type: "response.output_item.done", Item: &item})
		require.Error(t, err)
	}
}
