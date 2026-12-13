//go:build unit

package service

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/gin-gonic/gin"
)

type oauthLoadCase struct {
	body          []byte
	wire          string
	marker        []byte
	occurrences   int
	input, output int
}

func oauthLoadFixtures() [2]oauthLoadCase {
	body, text := oauthSpeedFixture(48, 2048)
	const first = `{"type":"response.function_call_arguments.delta","item_id":"fc_local_42","output_index":0,"delta":"{\"key\":"}`
	const last = `{"type":"response.function_call_arguments.delta","item_id":"fc_local_42","output_index":0,"delta":"\"alpha\"}"}`
	const call = `{"type":"function_call","name":"python_tool","id":"fc_local_42","call_id":"call_local_42","arguments":"{\"key\":\"alpha\"}"}`
	tool := "data: " + strings.Join([]string{
		`{"type":"response.output_item.added","output_index":0,"item":{"type":"function_call","name":"python_tool","id":"fc_local_42","call_id":"call_local_42","arguments":""}}`,
		first, last,
		`{"type":"response.output_item.done","output_index":0,"item":` + call + `}`,
		`{"type":"response.completed","response":{"id":"resp_one","created_at":7,"output":[` + call + `],"usage":{"input_tokens":9,"output_tokens":4}}}`,
	}, "\n\ndata: ") + "\n\n"
	return [2]oauthLoadCase{
		{body, text, []byte(`"delta":"visible"`), 64, 8192, 64},
		{[]byte(`{"model":"gpt-5.4","instructions":"Look up a value.","store":false,"stream":true,"tools":[{"type":"function","name":"python","parameters":{"type":"object","properties":{"key":{"type":"string"}}}}],"input":[{"role":"user","content":"look up alpha"}]}`),
			tool, []byte(`"delta":"{\"key\":"`), 1, 9, 4},
	}
}

// Each call owns its response reader, even when many workers use the same gateway.
type oauthLoadUpstream [2]oauthLoadCase

func (u *oauthLoadUpstream) Do(r *http.Request, _ string, id int64, _ int) (*http.Response, error) {
	defer r.Body.Close()
	if _, err := io.Copy(io.Discard, r.Body); err != nil {
		return nil, err
	}
	if r.URL.String() != "https://chatgpt.com/backend-api/codex/responses" {
		return nil, fmt.Errorf("unexpected fixture destination %s", r.URL)
	}
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}},
		Body: io.NopCloser(strings.NewReader(u[id%2].wire))}, nil
}

func (u *oauthLoadUpstream) DoWithTLS(r *http.Request, proxy string, id int64, concurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(r, proxy, id, concurrency)
}

type oauthLoadWriter struct {
	*httptest.ResponseRecorder
	marker []byte
	offset int
	first  time.Time
}

func (w *oauthLoadWriter) Flush() {
	w.ResponseRecorder.Flush()
	if w.first.IsZero() {
		if bytes.Contains(w.Body.Bytes()[w.offset:], w.marker) {
			w.first = time.Now()
		}
		w.offset = w.Body.Len()
	}
}

func (f *oauthLoadCase) measure(engine *gin.Engine, s *OpenAIGatewayService, a *Account) (time.Duration, error) {
	w := &oauthLoadWriter{ResponseRecorder: httptest.NewRecorder(), marker: f.marker}
	c := gin.CreateTestContextOnly(w, engine)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(f.body))
	c.Request.Header.Set("User-Agent", "codex_cli_rs/0.144.1")
	start := time.Now()
	res, err := s.Forward(c.Request.Context(), c, a, f.body)
	if err != nil {
		return 0, err
	}
	wire := w.Body.Bytes()
	if w.first.IsZero() || res == nil || w.Code != http.StatusOK || res.Usage.InputTokens != f.input ||
		res.Usage.OutputTokens != f.output || bytes.Count(wire, f.marker) != f.occurrences ||
		bytes.Count(wire, []byte(`"type":"response.completed"`)) != 1 {
		return 0, fmt.Errorf("incomplete output or usage, status=%d output=%d", w.Code, len(wire))
	}
	if a.ID%2 == 1 {
		last := bytes.Index(wire, []byte(`"delta":"\"alpha\"}"`))
		if last < bytes.Index(wire, f.marker) || !bytes.Contains(wire, []byte(`"name":"python"`)) ||
			bytes.Contains(wire, []byte(`"name":"python_tool"`)) || !bytes.Contains(wire, []byte(`"call_id":"call_local_42"`)) {
			return 0, fmt.Errorf("tool alias, id or argument fragments changed")
		}
	}
	return w.first.Sub(start), nil
}

func TestOAuthSkipsInapplicableClientToolScan(t *testing.T) {
	body := append([]byte(`{"tools":[{"type":"custom","name":"local"}],"history":"`), bytes.Repeat([]byte("x"), 1<<16)...)
	body = append(body, '"', '}')
	account := &Account{Platform: PlatformOpenAI, Type: AccountTypeOAuth}
	if n := testing.AllocsPerRun(16, func() {
		if shouldAdaptOpenCodeGoResponsesClientTools(account, body, false) ||
			shouldAdaptOpenAIResponsesClientToolsForPassthrough(account, body, false) {
			t.Fatal("unexpected tool conversion on OAuth")
		}
	}); n != 0 {
		t.Fatalf("inapplicable tool conversion allocated %.0f times per request", n)
	}
}

func BenchmarkOAuthLoad(b *testing.B) {
	for _, pass := range []bool{false, true} {
		for _, kind := range []string{"text", "tool", "mixed"} {
			for _, clients := range []int{1, 32} {
				b.Run(fmt.Sprintf("pass_%t/%s/c%d", pass, kind, clients), func(b *testing.B) {
					toolRequest := func(index int) bool {
						return kind == "tool" || kind == "mixed" && (index%clients+index/clients)%2 == 1
					}
					u := oauthLoadUpstream(oauthLoadFixtures())
					s := newOpenAIImageGenerationControlTestService(nil)
					s.httpUpstream, s.cache = &u, nil
					engine := gin.New()
					samples := make([]time.Duration, b.N)
					var wg, ready sync.WaitGroup
					start := make(chan struct{})
					for worker := range min(clients, b.N) {
						ready.Add(1)
						wg.Go(func() {
							var accounts [2]*Account
							for k := range accounts {
								accounts[k] = &Account{ID: int64(2*worker + 2 + k), Platform: PlatformOpenAI, Type: AccountTypeOAuth,
									Concurrency: 5, Status: StatusActive, Schedulable: true, Credentials: map[string]any{"access_token": "fixture"},
									Extra: map[string]any{"openai_passthrough": pass}}
							}
							ready.Done()
							<-start
							for i := worker; i < b.N; i += clients {
								k := 0
								if toolRequest(i) {
									k = 1
								}
								var err error
								samples[i], err = u[k].measure(engine, s, accounts[k])
								if err != nil {
									b.Errorf("request %d: %v", i, err)
									return
								}
							}
						})
					}
					ready.Wait()
					b.ReportAllocs()
					b.ResetTimer()
					close(start)
					wg.Wait()
					b.StopTimer()
					b.ReportMetric(float64(b.N)/b.Elapsed().Seconds(), "req/s")
					for k, label := range []string{"text", "args"} {
						var group []time.Duration
						for i, d := range samples {
							if toolRequest(i) == (k == 1) {
								group = append(group, d)
							}
						}
						if len(group) > 0 {
							slices.Sort(group)
							b.ReportMetric(float64(group[len(group)-1-len(group)/20].Microseconds()), label+"-p95-us")
						}
					}
				})
			}
		}
	}
}
