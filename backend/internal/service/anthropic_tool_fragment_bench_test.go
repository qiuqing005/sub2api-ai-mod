package service

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestBufferedToolArgumentsPreserveBytes(t *testing.T) {
	for _, raw := range []string{"", "{}", " \r{\t\n} ", "{", `{"key": 9007199254740993}`, "[]", "{\u00a0}", " \n", "{}\n{}"} {
		seed := raw
		if strings.Trim(raw, " \t\r\n") == "{}" || raw == " \r{\t\n} " {
			seed = ""
		}
		got := json.RawMessage(raw)
		want := append([]byte(seed), []byte(`"value":"`)...)
		got = appendRawJSON(got, `"value":"`)
		for range 64 {
			got = appendRawJSON(got, `\"x`)
			want = append(want, `\"x`...)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("input %q: assembled bytes changed", raw)
		}
	}
}

func TestBufferedToolArgumentsInterleaved(t *testing.T) {
	for _, replace := range []bool{true, false} {
		var args bufferedToolArguments
		first, second := json.RawMessage(`{ }`), json.RawMessage(`{"seed":2}`)
		args.add(&first, 7, "{}", replace)
		args.add(&second, 3, "", replace)
		args.add(&second, 3, "{}", replace)
		args.add(&first, 7, " \n", replace)
		args.add(&second, 3, " ", replace)
		wantSecond := `{"seed":2}{} `
		if replace {
			wantSecond = "{} "
		}
		if string(first) != "{} \n" || string(second) != wantSecond {
			t.Fatalf("replace=%t: first=%q second=%q", replace, first, second)
		}
	}
}

// Retain the pre-merge algorithm only as a benchmark control. Run the two
// benchmarks in the same binary to compare identical input and runtime settings.
func BenchmarkAnthropicBufferedToolArgumentsPrevious(b *testing.B) {
	previous := func(existing json.RawMessage, fragment string) json.RawMessage {
		var object map[string]json.RawMessage
		empty := json.Unmarshal(existing, &object) == nil && object != nil && len(object) == 0
		if len(existing) == 0 || empty {
			return json.RawMessage(fragment)
		}
		return json.RawMessage(string(existing) + fragment)
	}
	for _, chunks := range []int{16, 128, 512} {
		b.Run(fmt.Sprint(chunks), func(b *testing.B) {
			part := strings.Repeat("v", 64)
			b.ReportAllocs()
			b.SetBytes(int64(len(part) * chunks))
			for b.Loop() {
				data := previous(json.RawMessage(`{}`), `{"value":"`)
				for range chunks {
					data = previous(data, part)
				}
				data = previous(data, `"}`)
				if len(data) != len(`{"value":""}`)+chunks*len(part) {
					b.Fatal("incorrect assembled length")
				}
			}
		})
	}
}

func BenchmarkAnthropicBufferedToolArguments(b *testing.B) {
	for _, chunks := range []int{16, 128, 512} {
		b.Run(fmt.Sprint(chunks), func(b *testing.B) {
			part := strings.Repeat("v", 64)
			b.ReportAllocs()
			b.SetBytes(int64(len(part) * chunks))
			for b.Loop() {
				var args bufferedToolArguments
				data := json.RawMessage(`{}`)
				args.add(&data, 0, `{"value":"`, false)
				for range chunks {
					args.add(&data, 0, part, false)
				}
				args.add(&data, 0, `"}`, false)
				if len(data) != len(`{"value":""}`)+chunks*len(part) {
					b.Fatal("incorrect assembled length")
				}
			}
		})
	}
}
