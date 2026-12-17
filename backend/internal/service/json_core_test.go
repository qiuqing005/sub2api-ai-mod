//go:build unit && goexperiment.jsonv2

package service

import (
	"bytes"
	"encoding/json/jsontext"
	"math/rand"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestJSONCoreDispatchAndFallback(t *testing.T) {
	old := runtimeExtensions.Swap(nil)
	defer runtimeExtensions.Store(old)
	before := resourceStats()
	require.Equal(t, "go", before.Rust)
	plain := bytes.Repeat([]byte(`{"text":"C:\\src\\main.go\n"}`), 3000)
	require.False(t, JSONMayEscapePlainASCII(plain))
	require.Equal(t, before, resourceStats())
	publishExtensionUpdates(map[string]string{extRustCore: "true"})
	require.False(t, JSONMayEscapePlainASCII(plain))
	quoted := []byte(`"` + strings.Repeat(`a\\b\/c\t\r\n\"z`, 6000) + `"`)
	for _, tail := range []string{`"`, `\u0061"`, `\ud83c\udf10"`, `\uZZZZ"`, `\x"`, `\`, "\xff\"", "\x00\""} {
		body := append(bytes.Clone(quoted[:len(quoted)-1]), tail...)
		want, err := jsontext.AppendUnquote(nil, body)
		got, actual := unquoteToolOutput(body)
		require.Equal(t, err == nil, actual == nil)
		if err == nil {
			require.True(t, bytes.Equal(want, got))
		}
	}
	after := resourceStats()
	if nativeCoreReady {
		require.Equal(t, "active", after.Rust)
		require.Greater(t, after.Scans, before.Scans)
		require.Greater(t, after.Decodes, before.Decodes)
		require.Greater(t, after.Fallbacks, before.Fallbacks)
	} else {
		require.Equal(t, "fallback", after.Rust)
		require.Equal(t, before.Scans, after.Scans)
		require.Equal(t, before.Decodes, after.Decodes)
	}
	publishExtensionUpdates(map[string]string{extRustCore: "false"})
	_, err := unquoteToolOutput(quoted)
	require.NoError(t, err)
	require.Equal(t, after.Decodes, resourceStats().Decodes)
}

func TestJSONCoreEscapeBoundaries(t *testing.T) {
	old := runtimeExtensions.Swap(nil)
	defer runtimeExtensions.Store(old)
	publishExtensionUpdates(map[string]string{extRustCore: "true"})
	for n := 0; n < 33; n++ {
		for _, suffix := range []string{`\u0061`, `\\u0061`, `\\\u0061`, `\u003c`, `\u0000`, `\u00`, `\`, `\\`, `\n`, `\ud83c\udf10`, `\\u0061\u0061`} {
			raw := append(bytes.Repeat([]byte("a"), nativeJSONMin+n), suffix...)
			require.Equal(t, goJSONMayEscapePlainASCII([]byte(suffix)), JSONMayEscapePlainASCII(raw), "%d %q", n, suffix)
		}
	}
}

func TestJSONCoreNativeDifferential(t *testing.T) {
	if !nativeCoreReady {
		t.Skip("pure Go build")
	}
	rng := rand.New(rand.NewSource(1401))
	parts := []string{`abc`, `\\`, `\"`, `\\u0001`, `\t`, `\b`, `\n`, `\r`, `\/`, `\f`, "\xc3\xa9", "\xe4\xb8\xad", `01234567890123456789`}
	for i := 0; i < 1500; i++ {
		var s strings.Builder
		s.WriteByte('"')
		for j := 0; j < i%100+1; j++ {
			s.WriteString(parts[rng.Intn(len(parts))])
		}
		s.WriteByte('"')
		raw := []byte(s.String())
		want, err := jsontext.AppendUnquote(nil, raw)
		require.NoError(t, err)
		buf := bytes.Repeat([]byte{0xaa}, len(raw))
		n, ok := nativeUnquote(raw, buf[:len(raw)-2])
		require.True(t, ok)
		require.Equal(t, want, buf[:n])
		require.Equal(t, []byte{0xaa, 0xaa}, buf[len(raw)-2:])
	}
	_, ok := nativeUnquote([]byte(`"long"`), make([]byte, 3))
	require.False(t, ok)
}

func TestResponsesIngressReuseAndToolChecks(t *testing.T) {
	for _, input := range []string{
		`[{"type":"function_call_output","call_id":"a"},{"type":"item_reference","id":"a"}]`,
		`[{"type":"function_call","call_id":"a"},{"type":"function_call_output","call_id":"a"},{"type":"function_call_output","namespace":"agent","name":"create_thread"}]`,
		`[{"type":"custom_tool_call_output"},{"type":"tool_search_output"}]`,
		`[{"type":"mcp_tool_call_output","call_id":"a"},{"type":"function_call","call_id":"a"},{"type":"function_call_output","name":"automation_update"}]`,
		`[{"ty\u0070e":"\u0066unction_call_output","name":"send_message_to_thread_x","namespace":"a\u0067ent"}]`,
		`[{"type":"function_call_output","type":"tool_call","call_id":null}]`,
		`[{"type":"message","content":"function_call_output agent automation_update"}]`,
		`[{"type":" function_call_output "}]`,
	} {
		body := []byte(`{"model":" a ","input":` + input + `}`)
		fields := ParseOpenAIResponsesIngress(body)
		require.Equal(t, " a ", fields.Model)
		require.Equal(t, "a", fields.view.Model)
		check := fields.CheckToolOutputs()
		require.Equal(t, ResponsesInputHasAgentFunctionCallOutput(body), check.Agent)
		require.Equal(t, ResponsesInputHasFunctionCallOutputNamed(body, "automation_update"), check.Automation)
		require.Equal(t, ResponsesInputHasFunctionCallOutputNamed(body, "create_thread", "send_message_to_thread"), check.Delegation)
		var want FunctionCallOutputValidation
		if gjson.GetBytes(body, `input.#(type=="function_call_output")`).Exists() {
			want = ValidateFunctionCallOutputContextBytes(body)
		}
		require.Equal(t, want, check.Validation)
	}
	original := []byte(`{"model":"abcdef"}`)
	other := []byte(`{"model":"\u0061"}`)
	f := ParseOpenAIResponsesIngress(original)
	require.Len(t, other, len(original))
	require.False(t, f.view.matches(other))
	require.True(t, f.mayEscape(other))
	require.False(t, f.mayEscape(original))
	first := f.view
	first.MarkPatchSet("store", false)
	require.False(t, f.view.HasPatches())
}
