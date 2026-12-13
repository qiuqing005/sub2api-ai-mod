package service

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

// Two loopback HTTP hops. Measure the first text that reached the client,
// including gateway forwarding and flushing. The upstream has no inference delay.
func localAnthropicStream(tb testing.TB, wait <-chan struct{}) func(func()) (time.Duration, error) {
	tb.Helper()
	const first = `data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"first"}}`
	const stop = `data: {"type":"message_stop"}`
	end := strings.Repeat(`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"more text"}}`+"\n\n", 31) +
		`data: {"type":"message_delta","usage":{"output_tokens":32}}` + "\n\n" + stop + "\n\n"
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, `data: {"type":"message_start","message":{"usage":{"input_tokens":10}}}`, "\n\n", first, "\n\n")
		w.(http.Flusher).Flush()
		if wait != nil {
			select {
			case <-wait:
			case <-r.Context().Done():
				return
			}
		}
		io.WriteString(w, end)
	}))
	tb.Cleanup(up.Close)
	transport := &http.Transport{MaxIdleConnsPerHost: 64}
	tb.Cleanup(transport.CloseIdleConnections)
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
	svc := &GatewayService{}
	account := &Account{ID: 101}
	engine := gin.New()
	engine.POST("/v1/messages", func(c *gin.Context) {
		ctx := c.Request.Context()
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, up.URL, nil)
		if err != nil {
			tb.Error(err)
			return
		}
		resp, err := client.Do(req)
		if err != nil {
			tb.Error(err)
			return
		}
		defer resp.Body.Close()
		out, err := svc.handleStreamingResponseAnthropicAPIKeyPassthrough(ctx, resp, c, account, time.Now(), "claude")
		if err != nil || out == nil || out.usage.InputTokens != 10 || out.usage.OutputTokens != 32 {
			tb.Errorf("incorrect stream usage or termination: %v", err)
		}
	})
	gw := httptest.NewServer(engine)
	tb.Cleanup(gw.Close)
	return func(onFirst func()) (time.Duration, error) {
		start := time.Now()
		req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, gw.URL+"/v1/messages", nil)
		if err != nil {
			return 0, err
		}
		resp, err := client.Do(req)
		if err != nil {
			return 0, err
		}
		defer resp.Body.Close()
		scan := bufio.NewScanner(resp.Body)
		var elapsed time.Duration
		seenFirst, seenStop := false, false
		texts := 0
		for scan.Scan() {
			switch line := scan.Text(); {
			case line == first:
				if seenFirst || seenStop {
					return 0, fmt.Errorf("unexpected first text after first=%v stop=%v", seenFirst, seenStop)
				}
				seenFirst = true
				elapsed = time.Since(start)
				texts++
				if onFirst != nil {
					onFirst()
				}
			case strings.HasPrefix(line, `data: {"type":"content_block_delta"`):
				texts++
			case line == stop:
				seenStop = true
			}
		}
		if scan.Err() != nil || !seenStop || texts != 32 || !seenFirst || resp.StatusCode != http.StatusOK {
			return 0, fmt.Errorf("invalid stream: status=%d texts=%d first=%v terminal=%v read=%v", resp.StatusCode, texts, seenFirst, seenStop, scan.Err())
		}
		return elapsed, nil
	}
}

func TestAnthropicFirstTextBeforeUpstreamCompletion(t *testing.T) {
	gate := make(chan struct{})
	release := sync.OnceFunc(func() { close(gate) })
	call := localAnthropicStream(t, gate)
	defer release()
	if _, err := call(release); err != nil {
		t.Fatal(err)
	}
}

func BenchmarkAnthropicLocalFirstText(b *testing.B) {
	for _, concurrency := range []int{1, 32} {
		b.Run(fmt.Sprintf("c%d", concurrency), func(b *testing.B) {
			call := localAnthropicStream(b, nil)
			if _, err := call(nil); err != nil {
				b.Fatal(err)
			}
			samples := make([]time.Duration, b.N)
			var next atomic.Int64
			var wg sync.WaitGroup
			b.ResetTimer()
			for range min(concurrency, b.N) {
				wg.Go(func() {
					for {
						i := int(next.Add(1)) - 1
						if i >= len(samples) {
							return
						}
						d, err := call(nil)
						if err != nil {
							b.Error(err)
							return
						}
						samples[i] = d
					}
				})
			}
			wg.Wait()
			b.StopTimer()
			slices.Sort(samples)
			b.ReportMetric(float64(samples[(len(samples)-1)*95/100].Microseconds()), "p95-us")
			b.ReportMetric(float64(b.N)/b.Elapsed().Seconds(), "req/s")
		})
	}
}
