//go:build unit

package handler

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type heldResponsesUpstream struct {
	service.HTTPUpstream
	release chan struct{}
}

func (u *heldResponsesUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	n, err := io.Copy(io.Discard, req.Body)
	_ = req.Body.Close()
	if err != nil || n == 0 || n != req.ContentLength {
		return nil, fmt.Errorf("unexpected upload size %d, want %d: %v", n, req.ContentLength, err)
	}
	r, w := io.Pipe()
	go func() {
		defer w.Close()
		_, _ = io.WriteString(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"first\"}\n\n")
		<-u.release
		_, _ = io.WriteString(w, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_local\",\"status\":\"completed\",\"usage\":{\"input_tokens\":2,\"output_tokens\":1}}}\n\n")
	}()
	return &http.Response{Request: req, StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: r}, nil
}

type firstTextWriter struct {
	gin.ResponseWriter
	recorder *httptest.ResponseRecorder
	start    time.Time
	first    chan time.Duration
}

func (w *firstTextWriter) Flush() {
	w.ResponseWriter.Flush()
	if w.first != nil && bytes.Contains(w.recorder.Body.Bytes(), []byte(`"first"`)) {
		w.first <- time.Since(w.start)
		w.first = nil
	}
}

// Opt-in: force GC only in the isolated measurement process, never in the gateway.
func TestResponsesStreamMemoryProfile(t *testing.T) {
	mode := os.Getenv("SUB2API_STREAM_PROFILE")
	if mode == "" {
		t.Skip("set SUB2API_STREAM_PROFILE to default, zstd or disk")
	}
	gin.SetMode(gin.TestMode)
	const streams = 4
	mb := 8
	if os.Getenv("SUB2API_LARGE_PROFILE") != "" {
		mb = 32
	}
	if mode != "default" {
		settings := service.NewSettingService(&contentModerationHandlerSettingRepo{}, &config.Config{})
		key := "stream_body_" + mode + "_enabled"
		set := func(enabled bool) {
			require.NoError(t, settings.UpdateSettings(context.Background(), &service.SystemSettings{ExtensionFlags: service.ExtensionFlags{key: enabled}}))
		}
		set(true)
		t.Cleanup(func() { set(false) })
	}
	body := `{"model":"gpt-5.1","stream":true,"input":[{"role":"user","content":"` +
		strings.Repeat("Local test data ", mb<<16) + `"}]}`
	var samples []time.Duration
	for run := 0; run < 6; run++ {
		up := &heldResponsesUpstream{release: make(chan struct{})}
		h := newOpenAIResponsesFailoverTestHandler(t, up)
		first := make(chan time.Duration, streams)
		var wg sync.WaitGroup
		var before, during runtime.MemStats
		runtime.GC()
		runtime.GC()
		runtime.ReadMemStats(&before)
		for i := 0; i < streams; i++ {
			c, rec := newOpenAIResponsesFailoverTestContext(t, context.Background())
			c.Request.Body = io.NopCloser(strings.NewReader(body))
			c.Request.ContentLength = int64(len(body))
			wg.Add(1)
			go func() {
				defer wg.Done()
				c.Writer = &firstTextWriter{c.Writer, rec, time.Now(), first}
				h.Responses(c)
				if rec.Code != 200 || !strings.Contains(rec.Body.String(), "response.completed") {
					t.Errorf("invalid response %d: %.256s", rec.Code, rec.Body.String())
				}
			}()
		}
		timeout := time.NewTimer(20 * time.Second)
		for i := 0; i < streams; i++ {
			select {
			case duration := <-first:
				if run > 0 {
					samples = append(samples, duration)
				}
			case <-timeout.C:
				close(up.release)
				wg.Wait()
				t.Fatal("no first text flush")
			}
		}
		timeout.Stop()
		// Allow work scheduled after the first successful flush to settle.
		time.Sleep(400 * time.Millisecond)
		runtime.GC()
		runtime.GC()
		runtime.ReadMemStats(&during)
		close(up.release)
		wg.Wait()
		t.Logf("run=%d live_heap_delta=%.2f MiB allocated=%.2f MiB", run,
			float64(int64(during.HeapAlloc)-int64(before.HeapAlloc))/(1<<20),
			float64(during.TotalAlloc-before.TotalAlloc)/(1<<20))
	}
	slices.Sort(samples)
	t.Logf("%s %dx%d MiB, %d first text samples p50=%v p95=%v", mode, streams, mb, len(samples),
		samples[(len(samples)-1)/2], samples[(len(samples)*95+99)/100-1])
}
