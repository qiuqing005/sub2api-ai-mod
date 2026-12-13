//go:build unit

package service

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type oauthSpeedWriter struct {
	*httptest.ResponseRecorder
	flushed int
	first   time.Time
}

func (w *oauthSpeedWriter) Flush() {
	w.ResponseRecorder.Flush()
	if w.first.IsZero() && bytes.Contains(w.Body.Bytes()[w.flushed:], []byte(`"delta":"visible"`)) {
		w.first = time.Now()
	}
	w.flushed = w.Body.Len()
}

func oauthSpeedFixture(turns, textSize int) ([]byte, string) {
	body := `{"model":"gpt-5.4","instructions":"Answer briefly.","store":false,"stream":true,"input":[` +
		strings.TrimSuffix(strings.Repeat(`{"type":"message","role":"user","content":[{"type":"input_text","text":"`+
			strings.Repeat("x", textSize)+`"}]},`, turns), ",") + `]}`
	wire := `data: {"type":"response.created","response":{"id":"resp_fixture","created_at":7,"model":"gpt-5.4","status":"in_progress"}}` + "\n\n" +
		strings.Repeat(`data: {"type":"response.output_text.delta","delta":"visible","output_index":0,"content_index":0}`+"\n\n", 64) +
		`data: {"type":"response.completed","response":{"id":"resp_fixture","model":"gpt-5.4","created_at":7,"status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"` +
		strings.Repeat("visible", 64) + `"}]}],"usage":{"input_tokens":8192,"output_tokens":64}}}` + "\n\n"
	return []byte(body), wire
}

func runOAuthSpeedFixture(tb testing.TB, pass bool, body []byte, wire string) (time.Duration, []byte, []byte) {
	tb.Helper()
	up := &httpUpstreamRecorder{resp: &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(wire))}}
	s := newOpenAIImageGenerationControlTestService(up)
	account := &Account{ID: 17, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Concurrency: 5, Status: StatusActive, Schedulable: true,
		Credentials: map[string]any{"access_token": "local-fixture", "chatgpt_account_id": "fixture"}, Extra: map[string]any{"openai_passthrough": pass}}
	w := &oauthSpeedWriter{ResponseRecorder: httptest.NewRecorder()}
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(body))
	c.Request.Header.Set("User-Agent", "codex_cli_rs/0.144.1")
	c.Request.Header.Set("Session_id", "00000000-0000-4000-a000-000000000017")
	start := time.Now()
	res, err := s.Forward(c.Request.Context(), c, account, body)
	if err != nil || res == nil || res.Usage.InputTokens != 8192 || res.Usage.OutputTokens != 64 || w.first.IsZero() || w.Code != 200 || len(up.requests) != 1 {
		tb.Fatalf("OAuth forward: err=%v first=%v status=%d attempts=%d", err, !w.first.IsZero(), w.Code, len(up.requests))
	}
	if up.lastReq.URL.String() != "https://chatgpt.com/backend-api/codex/responses" || bytes.Count(w.Body.Bytes(), []byte(`"delta":"visible"`)) != 64 ||
		!bytes.Contains(w.Body.Bytes(), []byte(`"type":"response.completed"`)) || !gjson.GetBytes(up.lastBody, "stream").Bool() {
		tb.Fatal("OAuth route, body or stream mismatch")
	}
	return w.first.Sub(start), up.lastBody, w.Body.Bytes()
}

func TestOAuthSpeedWire(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, pass := range []bool{false, true} {
		body, wire := oauthSpeedFixture(48, 2048)
		_, up, down := runOAuthSpeedFixture(t, pass, body, wire)
		input := gjson.GetBytes(up, "input")
		if !input.IsArray() || !strings.Contains(input.Raw, strings.Repeat("x", 2048)) {
			t.Fatal("missing history")
		}
		// Native transformation may serialize maps in a different order.
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(up, &obj); err != nil {
			t.Fatal(err)
		}
		canonical, err := json.Marshal(obj)
		if err != nil {
			t.Fatal(err)
		}
		wantRequest := "16f38399e0dbf1a5454c7a78cbe6c1818ea9f67bf624d4677950a159b30ff9e0"
		if pass {
			wantRequest = "5053a049e2f587123d5b79821a670571414946be55f0614874f36713fc909522"
		}
		const wantStream = "72dd3a96704bd23ebc9a1be477bd5cfbe7c71380a281abaed87ff2df98f5ed05"
		if fmt.Sprintf("%x", sha256.Sum256(canonical)) != wantRequest || fmt.Sprintf("%x", sha256.Sum256(down)) != wantStream {
			t.Fatalf("OAuth request or response differs from q3 fixture, passthrough=%t", pass)
		}
	}
}

func TestOAuthSpeedEscapedKeys(t *testing.T) {
	body := []byte(`{"met\u0061data":null,"input":[{"type":"re\u0061soning","content":[{"text":"drop"}],"summary":[]},{"type":"message","i\u0064":"bad","call_\u0069d":"bad","content":{"metadata":123}}]}`)
	for _, normalize := range []func([]byte) ([]byte, bool, error){
		removeOpenAIOAuthUnsupportedFields, normalizeOpenAIResponsesReasoningContentReplay, sanitizeOpenAIResponsesInputItemIDs,
	} {
		out, changed, err := normalize(body)
		if err != nil || !changed {
			t.Fatalf("escaped-field normalization failed: %v", err)
		}
		body = out
	}
	if gjson.GetBytes(body, "metadata").Exists() || gjson.GetBytes(body, "input.0.content").Exists() ||
		gjson.GetBytes(body, "input.1.id").Exists() || gjson.GetBytes(body, "input.1.call_id").Exists() ||
		gjson.GetBytes(body, "input.1.content.metadata").Int() != 123 {
		t.Fatal("unexpected escaped-field result", string(body))
	}
}

func TestOAuthHTTPHistoryMatchesFullTransform(t *testing.T) {
	_, wire := oauthSpeedFixture(1, 10)
	forward := func(t *testing.T, body []byte) map[string]any {
		t.Helper()
		original := bytes.Clone(body)
		up := &httpUpstreamRecorder{resp: &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(wire))}}
		s := newOpenAIImageGenerationControlTestService(up)
		a := &Account{ID: 2, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Concurrency: 5,
			Status: StatusActive, Schedulable: true, Credentials: map[string]any{"access_token": "fixture"}}
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(body))
		c.Request.Header.Set("User-Agent", "codex_cli_rs/0.144.1")
		result, err := s.Forward(c.Request.Context(), c, a, body)
		require.NoError(t, err)
		require.Equal(t, 8192, result.Usage.InputTokens)
		require.Len(t, up.requests, 1)
		require.True(t, bytes.Equal(original, body))
		var out map[string]any
		require.NoError(t, decodeOpenAIJSONUseNumber(up.lastBody, &out))
		require.Equal(t, false, out["store"])
		require.Equal(t, true, out["stream"])
		if canReuseOpenAIJSONWire([]byte(`{}`)) {
			require.True(t, canReuseOpenAIJSONWire(up.lastBody), "upstream JSON contains duplicate keys or invalid text")
		}
		return out
	}
	const prefix = `{"model":"gpt-5.4","instructions":"Answer briefly.",`
	const input = `"input":[{"role":"user","content":"hello"}]}`
	for name, fields := range map[string]string{
		"unchanged":        `"store":false,"stream":true,`,
		"one flag":         `"store":true,"stream":true,`,
		"both flags":       `"store":true,"stream":false,`,
		"missing":          ``,
		"wrong types":      `"store":0,"stream":"true",`,
		"escaped keys":     `"st\u006fre":true,"str\u0065am":false,`,
		"escaped one":      `"st\u006fre":true,"stream":true,`,
		"duplicate":        `"store":false,"store":true,"stream":true,`,
		"nested duplicate": `"store":true,"stream":true,"extra":{"k":1,"k":2},`,
		"bad unicode":      `"store":true,"stream":true,"extra":"` + "\xff" + `",`,
		"mode":             `"store":true,"reasoning":{"m\u006fde":"pro"},`,
		"sampling":         `"store":true,"temper\u0061ture":0.2,"top_p":0.7,`,
		"include":          `"store":true,"include":["reasoning.encrypted_content","message.output_text.logpr\u006fbs"],`,
		"large number":     `"store":true,"stream":true,"extra":{"n":9007199254740993123,"store":true},`,
		"tool":             `"store":true,"tools":[{"type":"function","name":"python","parameters":{"type":null,"properties":{"stream":{"type":"string"}}}}],`,
		"system":           `"store":true,"input":[{"role":"system","content":"instruction"},{"role":"user","content":"hi"}]}`,
		"search":           `"store":true,"input":[{"type":"web_search_call","id":"ws_0","action":{"type":"search","query":"test"}},{"role":"user","content":"hi"}]}`,
		"legacy":           `"stream":true,"mess\u0061ges":[{"role":"user","content":"hi"}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			if !strings.HasSuffix(fields, "}") {
				fields += input
			}
			body := []byte(prefix + fields)
			if name == "sampling" || name == "include" {
				body = bytes.Replace(body, []byte("gpt-5.4"), []byte("gpt-6.2-astra"), 1)
			}
			want := forward(t, body)
			// Pad without changing the data so the same request takes the large HTTP path.
			large := append(bytes.Clone(body), bytes.Repeat([]byte{' '}, largeOpenAIRequestBytes)...)
			got := forward(t, large)
			require.Equal(t, want, got)
			if name == "include" {
				require.Equal(t, []any{"reasoning.encrypted_content"}, got["include"])
			}
		})
	}
}

func BenchmarkOAuthHTTPHistory(b *testing.B) {
	gin.SetMode(gin.TestMode)
	for _, mib := range []int{8, 32} {
		for _, mode := range []string{"rewrite_false", "rewrite_true", "tools"} {
			b.Run(fmt.Sprintf("%dMiB/%s", mib, mode), func(b *testing.B) {
				up := oauthLoadUpstream(oauthLoadFixtures())
				up[0].body, _ = oauthSpeedFixture(mib*16, 64<<10)
				switch mode {
				case "rewrite_true":
					up[0].body = bytes.Replace(up[0].body, []byte(`"store":false`), []byte(`"store":true`), 1)
				case "tools":
					up[0].body = bytes.Replace(up[0].body, []byte(`"input":`),
						[]byte(`"tools":[{"type":"function","name":"python","parameters":{"type":"object"}}],"include":["reasoning.encrypted_content"],"input":`), 1)
				}
				s := newOpenAIImageGenerationControlTestService(nil)
				s.httpUpstream, s.cache = &up, nil
				a := &Account{ID: 2, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Concurrency: 5,
					Status: StatusActive, Schedulable: true, Credentials: map[string]any{"access_token": "fixture"}}
				engine := gin.New()
				b.SetBytes(int64(len(up[0].body)))
				b.ReportAllocs()
				b.ResetTimer()
				for range b.N {
					if _, err := up[0].measure(engine, s, a); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}

func BenchmarkOAuthLiteSearchHistory(b *testing.B) {
	body := []byte(`{"input":[{"type":"message","role":"user","content":"` + strings.Repeat("x", 8<<20) +
		`"},{"type":"web_search_call","id":"ws_fixture"},{"type":"compaction_trigger"}]}`)
	b.ReportAllocs()
	b.SetBytes(int64(len(body)))
	b.ResetTimer()
	for range b.N {
		out, changed, err := ensureOpenAIOAuthWebSearchToolForHistoryBody(body, true)
		if err != nil || !changed || len(out) <= len(body) {
			b.Fatal("search history was not repaired", err)
		}
	}
}

func BenchmarkOAuthSpeed(b *testing.B) {
	for _, pass := range []bool{false, true} {
		for _, size := range []struct {
			name        string
			turns, text int
		}{{"short", 1, 16}, {"history", 48, 2048}} {
			body, wire := oauthSpeedFixture(size.turns, size.text)
			b.Run(fmt.Sprintf("pass_%t/%s", pass, size.name), func(b *testing.B) {
				samples := make([]time.Duration, b.N)
				b.ReportAllocs()
				b.ResetTimer()
				for i := range b.N {
					samples[i], _, _ = runOAuthSpeedFixture(b, pass, body, wire)
				}
				b.StopTimer()
				slices.Sort(samples)
				b.ReportMetric(float64(samples[(len(samples)-1)*95/100].Microseconds()), "first-p95-us")
			})
		}
	}
}
