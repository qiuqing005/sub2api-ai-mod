//go:build unit && linux

package handler

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// Keep the wire length exact. Nearly all bytes belong to the last tool
// result, including escaped line breaks, paths, quotes and varying offsets.
func toolResultMatrixInput(size int, legacy bool) string {
	prefix := `{"model":"gpt-5.1","stream":true,"parallel_tool_calls":true,"tool_choice":"auto","tools":[{"type":"function","name":"read_file","parameters":{"type":"object","properties":{"path":{"type":"string"}}}},{"type":"function","name":"terminal","parameters":{"type":"object","properties":{"command":{"type":"string"}}}}],"input":[` +
		`{"role":"user","content":"Check this file."},{"type":"function_call","name":"read_file","arguments":"{\"path\":\"main.go\"}","call_id":"fc_file"},{"type":"function_call_output","call_id":"fc_file","output":"package example\n"},` +
		`{"role":"assistant","content":"Checking the build."},{"role":"user","content":"Read the logs."},{"type":"function_call","name":"read_file","call_id":"fc_log","arguments":"{\"path\":\"build.log\"}"},{"type":"function_call","name":"terminal","call_id":"fc_test","arguments":"{\"command\":\"go test\"}"},` +
		`{"type":"function_call_output","call_id":"fc_test","output":"ok"},{"type":"function_call_output","call_id":"fc_log","output":"`
	if legacy {
		prefix = strings.ReplaceAll(prefix, `"fc_`, `"call_`)
	}
	const suffix = `"},{"role":"user","content":"Summarize the output."}]}`
	const sample = `  main.go:123  {\"file\":\"src\\lib.go\",\"message\":\"building package example; tests passed\"}\n`
	var b strings.Builder
	b.Grow(size)
	b.WriteString(prefix)
	var line [24]byte
	for i := int64(0); b.Len()+len(sample)+len(suffix)+len(line) <= size; i++ {
		b.Write(strconv.AppendInt(line[:0], i, 10))
		b.WriteString(sample)
	}
	b.WriteString(strings.Repeat("x", size-b.Len()-len(suffix)))
	b.WriteString(suffix)
	return b.String()
}

type matrixToolUpstream struct {
	*heldResponsesUpstream
	hits, calls, compressed atomic.Int64
}

func (u *matrixToolUpstream) Do(req *http.Request, proxy string, id int64, n int) (*http.Response, error) {
	u.calls.Add(1)
	if req.Header.Get("Content-Encoding") == "zstd" {
		u.compressed.Add(1)
	}
	if b, ok := req.Body.(interface{ SegmentedUpload() bool }); ok && b.SegmentedUpload() {
		u.hits.Add(1)
	}
	return u.heldResponsesUpstream.Do(req, proxy, id, n)
}

func responsesMatrixInput(size int, tools bool) string {
	prefix := `{"model":"gpt-5.1","stream":true,"input":[{"role":"user","content":"Review this change."},{"role":"assistant","content":"Please send it."},`
	if tools {
		prefix += `{"type":"function_call","name":"read_file","arguments":"{\"path\":\"test.go\"}","call_id":"call_file"},{"type":"function_call_output","call_id":"call_file","output":"package example"},`
	}
	prefix += `{"role":"user","content":"`
	suffix := `"}]}`
	if tools {
		suffix = `"}],"tools":[{"type":"function","name":"read_file","parameters":{"type":"object","properties":{"path":{"type":"string"}}}}]}`
	}
	var b strings.Builder
	b.Grow(size)
	b.WriteString(prefix)
	const sample = `func localSample(key int) int { return key * 42 } // local example `
	for b.Len()+len(sample)+len(suffix) <= size {
		b.WriteString(sample)
	}
	b.WriteString(sample[:size-b.Len()-len(suffix)])
	b.WriteString(suffix)
	return b.String()
}

// Exercise escaped history independently of the tool switch. Keep both chat
// representations in each turn and include the mixed case with tool results.
func historyMatrixInput(size int, tools bool) string {
	const prefix = `{"model":"gpt-5.1","stream":true,"input":[`
	const suffix = `{"role":"user","content":"Continue."}]}`
	const sample = `\"build\": \"C:\\src\\main.go\"\n\tok \u4e2d\ud83c\udf10 `
	const user = `{"role":"user","content":"`
	const assistant = `"},{"type":"message","role":"assistant","content":[{"type":"output_text","text":"`
	const end = `"}]},`
	var b strings.Builder
	b.Grow(size)
	if tools {
		tool := toolResultMatrixInput(size/2, false)
		b.WriteString(strings.TrimSuffix(tool, `]}`))
		b.WriteByte(',')
	} else {
		b.WriteString(prefix)
	}
	for i := 0; i < 16; i++ {
		available := (size-b.Len()-len(suffix))/(16-i) - len(user) - len(assistant) - len(end)
		for _, head := range []string{user, assistant} {
			b.WriteString(head)
			for j := 0; j < available/2/len(sample); j++ {
				b.WriteString(sample)
			}
		}
		b.WriteString(strings.Repeat("x", available%(2*len(sample))))
		b.WriteString(end)
	}
	b.WriteString(suffix)
	return b.String()
}

// Each configuration runs in its own Linux process. Sample retention with all
// streams open separately from latency so the artificial hold never enters TTFT.
func TestResponsesLinuxMatrix(t *testing.T) {
	mode := os.Getenv("SUB2API_MATRIX")
	if mode == "" {
		t.Skip("opt-in Linux allocation and first-text measurements")
	}
	gin.SetMode(gin.TestMode)
	streams, err := strconv.Atoi(os.Getenv("MATRIX_CONCURRENCY"))
	require.NoError(t, err)
	require.Positive(t, streams)
	size, err := strconv.Atoi(os.Getenv("MATRIX_BYTES"))
	require.NoError(t, err)
	require.GreaterOrEqual(t, size, 4096)
	nsamples, err := strconv.Atoi(os.Getenv("MATRIX_SAMPLES"))
	require.NoError(t, err)
	require.Positive(t, nsamples)
	var interval time.Duration
	if value := os.Getenv("MATRIX_BATCH_INTERVAL"); value != "" {
		interval, err = time.ParseDuration(value)
		require.NoError(t, err)
		require.Positive(t, interval)
	}
	kind := os.Getenv("MATRIX_KIND")
	var body string
	toolResults := strings.HasPrefix(kind, "result")
	compression := strings.HasSuffix(kind, "zstd")
	if strings.Contains(kind, "history") {
		require.GreaterOrEqual(t, size, 1<<20)
		body = historyMatrixInput(size, toolResults)
	} else if toolResults {
		body = toolResultMatrixInput(size, strings.Contains(kind, "legacy"))
	} else {
		body = responsesMatrixInput(size, kind == "tools")
	}
	require.Len(t, body, size)
	if mode != "before" && mode != "default" {
		settings := service.NewSettingService(&contentModerationHandlerSettingRepo{}, &config.Config{})
		flags := service.ExtensionFlags{"responses_segmented_json_enabled": true, "responses_segmented_zstd_enabled": true}
		if mode == "optimized" {
			flags["responses_tool_memory_enabled"] = true
		}
		if mode == "storage" || mode == "optimized" {
			flags["stream_body_zstd_enabled"], flags["stream_body_disk_enabled"] = true, true
		}
		if os.Getenv("MATRIX_RUST") == "1" {
			flags["rust_core_enabled"] = true
		}
		if os.Getenv("MATRIX_SMART") == "1" {
			flags["smart_resources_enabled"] = true
		}
		set := func() {
			require.NoError(t, settings.UpdateSettings(context.Background(), &service.SystemSettings{ExtensionFlags: flags}))
		}
		set()
		t.Cleanup(func() {
			for key := range flags {
				flags[key] = false
			}
			set()
		})
	}
	up := &matrixToolUpstream{heldResponsesUpstream: &heldResponsesUpstream{release: make(chan struct{})}}
	h := newResponsesTestHandlerWithAccounts(t, up, func(accounts []service.Account) {
		if compression {
			for i := range accounts {
				accounts[i].Extra = map[string]any{"codex_request_compression": true}
			}
		}
	})
	budget := httputil.NewBodyMemoryBudget(3 << 30)
	var firsts, totals []time.Duration
	var live float64
	var heldHeap uint64
	batch := func(hold bool) {
		first, total := make(chan time.Duration, streams), make(chan time.Duration, streams)
		var wg sync.WaitGroup
		var startMem, heldMem runtime.MemStats
		if hold {
			runtime.GC()
			runtime.ReadMemStats(&startMem)
		}
		start := make(chan struct{})
		for range streams {
			ctx, release := httputil.WithRequestBodyMemoryBudget(context.Background(), budget)
			c, rec := newOpenAIResponsesFailoverTestContext(t, ctx)
			c.Request.Body = io.NopCloser(strings.NewReader(body))
			c.Request.ContentLength = int64(len(body))
			wg.Go(func() {
				defer release()
				<-start
				now := time.Now()
				c.Writer = &firstTextWriter{c.Writer, rec, now, first}
				h.Responses(c)
				total <- time.Since(now)
				if rec.Code != 200 || !strings.Contains(rec.Body.String(), "response.completed") {
					t.Errorf("unexpected response %d: %.256s", rec.Code, rec.Body.String())
				}
			})
		}
		close(start)
		if hold {
			deadline := time.NewTimer(40 * time.Second)
			for range streams {
				select {
				case <-first:
				case <-deadline.C:
					close(up.release)
					wg.Wait()
					t.Fatal("first visible text was not flushed")
				}
			}
			deadline.Stop()
			time.Sleep(650 * time.Millisecond)
			runtime.GC()
			runtime.GC()
			runtime.ReadMemStats(&heldMem)
			heldHeap = heldMem.HeapAlloc
			live = float64(int64(heldMem.HeapAlloc)-int64(startMem.HeapAlloc)) / (1 << 20)
			close(up.release)
		}
		wg.Wait()
		if !hold {
			require.Len(t, first, streams)
			for range streams {
				firsts = append(firsts, <-first)
				totals = append(totals, <-total)
			}
		}
	}
	batch(true)
	up.calls.Store(0)
	up.hits.Store(0)
	up.compressed.Store(0)
	var before, after runtime.MemStats
	var cpu0, cpu1 syscall.Rusage
	cpu := func(x syscall.Rusage) float64 { return float64(x.Utime.Nano()+x.Stime.Nano()) / 1e9 }
	runtime.GC()
	runtime.ReadMemStats(&before)
	require.NoError(t, syscall.Getrusage(syscall.RUSAGE_SELF, &cpu0))
	start := time.Now()
	late := 0
	for len(firsts) < nsamples {
		batch(false)
		if interval > 0 {
			// Hold the same arrival schedule without including idle time in TTFT.
			until := time.Until(start.Add(time.Duration(len(firsts)/streams) * interval))
			if until < 0 {
				late++
			}
			time.Sleep(until)
		}
	}
	elapsed := time.Since(start)
	require.NoError(t, syscall.Getrusage(syscall.RUSAGE_SELF, &cpu1))
	runtime.ReadMemStats(&after)
	if interval > 0 {
		t.Logf("interval %s, late batches %d", interval, late)
	}
	slices.Sort(firsts)
	slices.Sort(totals)
	percentile := func(a []time.Duration, pct int) float64 {
		return float64(a[(len(a)*pct+99)/100-1]) / 1e6
	}
	if toolResults || os.Getenv("MATRIX_DETAILS") == "1" {
		require.EqualValues(t, len(firsts), up.calls.Load())
		if compression {
			require.Equal(t, up.calls.Load(), up.compressed.Load())
		} else {
			require.Zero(t, up.compressed.Load())
		}
		reason := "none"
		switch {
		case mode != "optimized":
			reason = "disabled"
		case size < 2<<20:
			reason = "small"
		case toolResults && size <= 8<<20 && up.hits.Load() < up.calls.Load() && !strings.Contains(kind, "legacy"):
			reason = "isolated_budget"
		case strings.Contains(kind, "legacy"):
			reason = "call_id_rewrite"
		case up.hits.Load() != up.calls.Load():
			reason = "unclassified"
		}
		fmt.Printf("toolmatrix,%s,%s,%d,%d,%d,%.2f,%.2f,%.2f,%.3f,%.2f,%.2f,%.2f,%.2f,%.3f,%d,%s,%.2f,%.2f,%.2f\n",
			mode, kind, size, streams, len(firsts), float64(cpu1.Maxrss)/1024, live, float64(after.TotalAlloc-before.TotalAlloc)/(1<<20),
			cpu(cpu1)-cpu(cpu0), percentile(firsts, 50), percentile(firsts, 95), percentile(firsts, 99), percentile(totals, 95), elapsed.Seconds(),
			up.hits.Load(), reason, 100*(cpu(cpu1)-cpu(cpu0))/elapsed.Seconds(), float64(heldHeap)/(1<<20), percentile(totals, 50))
		return
	}
	fmt.Printf("matrix,%s,%s,%d,%d,%d,%.2f,%.2f,%.2f,%.3f,%.2f,%.2f,%.2f,%.2f,%.3f\n",
		mode, kind, size, streams, len(firsts), float64(cpu1.Maxrss)/1024, live, float64(after.TotalAlloc-before.TotalAlloc)/(1<<20),
		cpu(cpu1)-cpu(cpu0), percentile(firsts, 50), percentile(firsts, 95), percentile(firsts, 99), percentile(totals, 95), elapsed.Seconds())
}
