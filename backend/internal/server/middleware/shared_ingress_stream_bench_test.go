package middleware

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	bodyutil "github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/gin-gonic/gin"
)

// Only shared ingress is under test. The provider, account and network beyond
// loopback are deliberately absent; the proxy flushes each SSE frame.
type ingressFixture struct {
	path, first, last string
	body              []byte
}

func newIngressFixture(gemini bool, turns int) ingressFixture {
	var f ingressFixture
	var b strings.Builder
	record := `{"role":"user","content":[{"type":"input_text","text":"`
	if gemini {
		f.path, f.first, f.last = "/v1beta/models/fixture:streamGenerateContent", `data: {"candidates":[{"content":{"parts":[{"text":"first"}]}}]}`, `data: {"candidates":[{"finishReason":"STOP"}]}`
		b.WriteString(`{"contents":[`)
		record = `{"role":"user","parts":[{"text":"`
	} else {
		f.path, f.first, f.last = "/v1/responses", `data: {"type":"response.output_text.delta","delta":"first"}`, `data: {"type":"response.completed"}`
		b.WriteString(`{"model":"fixture","stream":true,"input":[`)
	}
	text := strings.Repeat("sample text ", 64)
	for i := 0; i < turns; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(record)
		b.WriteString(text)
		b.WriteString(`"}]}`)
	}
	b.WriteString(`]}`)
	f.body = []byte(b.String())
	return f
}

func localIngress(tb testing.TB, f ingressFixture, finish <-chan struct{}) (string, *http.Client) {
	tb.Helper()
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil || r.URL.Path != f.path || !bytes.Equal(body, f.body) {
			http.Error(w, "fixture request changed", 400)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, ": heartbeat\n\n", f.first, "\n\n")
		w.(http.Flusher).Flush()
		if finish != nil {
			select {
			case <-finish:
			case <-r.Context().Done():
				return
			}
		}
		fmt.Fprint(w, f.last, "\n\n")
	}))
	tb.Cleanup(up.Close)
	target, err := url.Parse(up.URL)
	if err != nil {
		tb.Fatal(err)
	}
	tr := &http.Transport{MaxIdleConnsPerHost: 64}
	tb.Cleanup(tr.CloseIdleConnections)
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.Transport = tr
	proxy.FlushInterval = -1
	engine := gin.New()
	engine.Use(RequestBodyLimit(2<<20, bodyutil.NewBodyMemoryBudget(128<<20)), GroupModelAllowlist(), RejectConflictingRequestFields())
	path := f.path
	if strings.HasPrefix(path, "/v1beta/") {
		path = "/v1beta/models/*modelAction"
	}
	engine.POST(path, gin.WrapH(proxy))
	gw := httptest.NewServer(engine)
	tb.Cleanup(gw.Close)
	client := &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: 64}, Timeout: 5 * time.Second}
	tb.Cleanup(client.CloseIdleConnections)
	return gw.URL + f.path, client
}

func observeIngress(client *http.Client, endpoint string, f ingressFixture, onFirst func()) (time.Duration, error) {
	start := time.Now()
	resp, err := client.Post(endpoint, "application/json", bytes.NewReader(f.body))
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return 0, fmt.Errorf("status %d", resp.StatusCode)
	}
	scan := bufio.NewScanner(resp.Body)
	var first time.Duration
	seenText, terminal := false, false
	for scan.Scan() {
		switch scan.Text() {
		case f.first:
			if seenText || terminal {
				return 0, fmt.Errorf("unexpected repeated or late text")
			}
			first = time.Since(start)
			seenText = true
			if onFirst != nil {
				onFirst()
			}
		case f.last:
			if !seenText || terminal {
				return 0, fmt.Errorf("unexpected terminal")
			}
			terminal = true
		}
	}
	if err := scan.Err(); err != nil {
		return 0, err
	}
	if !terminal {
		return 0, fmt.Errorf("missing terminal frame")
	}
	return first, nil
}

func TestSharedIngressDeliversTextBeforeCompletion(t *testing.T) {
	for _, g := range []bool{false, true} {
		f := newIngressFixture(g, 4)
		t.Run(f.path, func(t *testing.T) {
			done := make(chan struct{})
			var signal sync.Once
			unblock := func() { signal.Do(func() { close(done) }) }
			defer unblock()
			endpoint, client := localIngress(t, f, done)
			if _, err := observeIngress(client, endpoint, f, unblock); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func BenchmarkSharedIngressFirstText(b *testing.B) {
	for _, g := range []bool{false, true} {
		for _, turns := range []int{1, 256} {
			f := newIngressFixture(g, turns)
			for _, workers := range []int{1, 32} {
				b.Run(fmt.Sprintf("%s/%dturns/c%d", map[bool]string{false: "responses", true: "gemini"}[g], turns, workers), func(b *testing.B) {
					endpoint, client := localIngress(b, f, nil)
					if _, err := observeIngress(client, endpoint, f, nil); err != nil {
						b.Fatal(err)
					}
					samples := make([]time.Duration, b.N)
					var seq atomic.Int64
					var wg sync.WaitGroup
					b.ResetTimer()
					for range min(workers, b.N) {
						wg.Add(1)
						go func() {
							defer wg.Done()
							for {
								i := int(seq.Add(1)) - 1
								if i >= len(samples) {
									return
								}
								d, err := observeIngress(client, endpoint, f, nil)
								if err != nil {
									b.Error(err)
									return
								}
								samples[i] = d
							}
						}()
					}
					wg.Wait()
					b.StopTimer()
					slices.Sort(samples)
					b.ReportMetric(float64(samples[(b.N-1)/2].Microseconds()), "p50-us")
					b.ReportMetric(float64(samples[(b.N-1)*95/100].Microseconds()), "p95-us")
					b.ReportMetric(float64(b.N)/b.Elapsed().Seconds(), "req/s")
				})
			}
		}
	}
}
