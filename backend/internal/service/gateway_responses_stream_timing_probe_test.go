//go:build unit

package service

// Real-time delivery probe for the Responses -> Anthropic bridge.
//
// httptest.ResponseRecorder only proves that bytes exist after the handler
// returns. These tests run ForwardAsResponses behind a real TCP server, feed
// the fake upstream through an io.Pipe, and WITHHOLD the terminal events
// (message_delta/message_stop). A visible delta can therefore only reach the
// HTTP client if the gateway really wrote and flushed it mid-stream; whole
// response buffering makes the wait time out instead of passing late.

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const (
	timingProbeArrival = 2 * time.Second        // generous upper bound for a flushed frame
	timingProbeSilence = 400 * time.Millisecond // window that must stay silent when buffered
)

type timingProbeUpstream struct {
	body io.ReadCloser
}

func (u *timingProbeUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	if req.Body != nil {
		_, _ = io.Copy(io.Discard, req.Body)
	}
	header := http.Header{}
	header.Set("Content-Type", "text/event-stream")
	header.Set("x-request-id", "req_timing_probe")
	return &http.Response{StatusCode: http.StatusOK, Header: header, Body: u.body, Request: req}, nil
}

func (u *timingProbeUpstream) DoWithTLS(req *http.Request, proxy string, id int64, concurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxy, id, concurrency)
}

type timingProbeEvent struct {
	typ  string
	data string
	at   time.Time
}

type timingProbeResult struct {
	result *ForwardResult
	err    error
}

type timingProbe struct {
	t        *testing.T
	upstream *io.PipeWriter
	events   chan timingProbeEvent
	headers  chan *http.Response
	done     chan timingProbeResult
	seen     []timingProbeEvent
}

// timingProbeBufferingWriter emulates a middleware that collects the body and
// ignores Flush. It exists only to prove the probe detects whole-body buffering.
type timingProbeBufferingWriter struct {
	gin.ResponseWriter
	buf bytes.Buffer
}

func (w *timingProbeBufferingWriter) Write(p []byte) (int, error) { return w.buf.Write(p) }
func (w *timingProbeBufferingWriter) WriteString(s string) (int, error) {
	return w.buf.WriteString(s)
}
func (w *timingProbeBufferingWriter) Flush() {}

func timingProbeBufferingMiddleware(c *gin.Context) {
	original := c.Writer
	buffered := &timingProbeBufferingWriter{ResponseWriter: original}
	c.Writer = buffered
	c.Next()
	c.Writer = original
	_, _ = original.Write(buffered.buf.Bytes())
	original.Flush()
}

func startTimingProbe(t *testing.T, requestBody string, middleware ...gin.HandlerFunc) *timingProbe {
	t.Helper()
	gin.SetMode(gin.TestMode)
	pipeReader, pipeWriter := io.Pipe()
	svc := &GatewayService{
		cfg:          &config.Config{Gateway: config.GatewayConfig{StreamDataIntervalTimeout: 30}},
		httpUpstream: &timingProbeUpstream{body: pipeReader},
	}
	account := &Account{ID: 9101, Name: "timing-probe", Platform: PlatformAnthropic, Type: AccountTypeAPIKey,
		Concurrency: 1, Credentials: map[string]any{"api_key": "fixture"}}

	p := &timingProbe{
		t:        t,
		upstream: pipeWriter,
		events:   make(chan timingProbeEvent, 256),
		headers:  make(chan *http.Response, 1),
		done:     make(chan timingProbeResult, 1),
	}
	engine := gin.New()
	engine.Use(middleware...)
	engine.POST("/v1/responses", func(c *gin.Context) {
		body, err := io.ReadAll(c.Request.Body)
		if err != nil {
			p.done <- timingProbeResult{err: err}
			return
		}
		result, err := svc.ForwardAsResponses(c.Request.Context(), c, account, body, nil)
		p.done <- timingProbeResult{result: result, err: err}
	})
	server := httptest.NewServer(engine)

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		_ = pipeWriter.Close()
		server.Close()
	})

	client := &http.Client{Transport: &http.Transport{DisableCompression: true}}
	go func() {
		defer close(p.events)
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+"/v1/responses", strings.NewReader(requestBody))
		if err != nil {
			close(p.headers)
			return
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			close(p.headers)
			return
		}
		defer resp.Body.Close()
		p.headers <- resp
		reader := bufio.NewReader(resp.Body)
		var typ string
		var data strings.Builder
		for {
			line, err := reader.ReadString('\n')
			trimmed := strings.TrimRight(line, "\r\n")
			switch {
			case strings.HasPrefix(trimmed, "event:"):
				typ = strings.TrimSpace(strings.TrimPrefix(trimmed, "event:"))
			case strings.HasPrefix(trimmed, "data:"):
				data.WriteString(strings.TrimSpace(strings.TrimPrefix(trimmed, "data:")))
			case trimmed == "" && (typ != "" || data.Len() > 0):
				p.events <- timingProbeEvent{typ: typ, data: data.String(), at: time.Now()}
				typ = ""
				data.Reset()
			case trimmed != "" && !strings.HasPrefix(trimmed, ":"):
				// Non-SSE body (for example buffered JSON): surface it as one event.
				p.events <- timingProbeEvent{typ: "raw", data: trimmed, at: time.Now()}
			}
			if err != nil {
				return
			}
		}
	}()
	return p
}

// send writes raw upstream SSE bytes and returns the write time.
func (p *timingProbe) send(raw string) time.Time {
	p.t.Helper()
	at := time.Now()
	_, err := io.WriteString(p.upstream, raw)
	require.NoError(p.t, err)
	return at
}

func (p *timingProbe) closeUpstream() { _ = p.upstream.Close() }

// waitFor blocks until an event matching match arrives.
func (p *timingProbe) waitFor(what string, match func(timingProbeEvent) bool) timingProbeEvent {
	p.t.Helper()
	deadline := time.NewTimer(timingProbeArrival)
	defer deadline.Stop()
	for {
		select {
		case ev, ok := <-p.events:
			if !ok {
				p.t.Fatalf("client stream ended before %s; seen=%v", what, p.types())
			}
			p.seen = append(p.seen, ev)
			if match(ev) {
				return ev
			}
		case <-deadline.C:
			p.t.Fatalf("%s did not reach the HTTP client within %s while upstream terminal events were withheld; seen=%v",
				what, timingProbeArrival, p.types())
		}
	}
}

// expectSilence asserts no event matching match reaches the client in window.
func (p *timingProbe) expectSilence(what string, window time.Duration, match func(timingProbeEvent) bool) {
	p.t.Helper()
	timer := time.NewTimer(window)
	defer timer.Stop()
	for {
		select {
		case ev, ok := <-p.events:
			if !ok {
				return
			}
			p.seen = append(p.seen, ev)
			if match(ev) {
				p.t.Fatalf("unexpected %s reached the client: %s %s", what, ev.typ, ev.data)
			}
		case <-timer.C:
			return
		}
	}
}

func (p *timingProbe) finish() timingProbeResult {
	p.t.Helper()
	for ev := range p.events {
		p.seen = append(p.seen, ev)
	}
	select {
	case res := <-p.done:
		return res
	case <-time.After(timingProbeArrival):
		p.t.Fatalf("ForwardAsResponses did not return")
		return timingProbeResult{}
	}
}

func (p *timingProbe) types() []string {
	out := make([]string, 0, len(p.seen))
	for _, ev := range p.seen {
		out = append(out, ev.typ)
	}
	return out
}

// requireNoTerminalYet fails when a terminal event was observed before the
// visible delta under test: that would mean the delta was not delivered first.
func (p *timingProbe) requireNoTerminalYet() {
	p.t.Helper()
	for _, ev := range p.seen {
		if isTimingProbeTerminal(ev) {
			p.t.Fatalf("terminal event %s arrived before the visible delta was confirmed; seen=%v", ev.typ, p.types())
		}
	}
}

func isTimingProbeTerminal(ev timingProbeEvent) bool {
	switch ev.typ {
	case "response.completed", "response.incomplete", "response.failed", "response.done":
		return true
	}
	return false
}

func timingProbeType(typ string) func(timingProbeEvent) bool {
	return func(ev timingProbeEvent) bool { return ev.typ == typ }
}

func timingProbeDelta(typ, delta string) func(timingProbeEvent) bool {
	return func(ev timingProbeEvent) bool {
		return ev.typ == typ && gjson.Get(ev.data, "delta").String() == delta
	}
}

func timingProbeVisible(ev timingProbeEvent) bool {
	switch ev.typ {
	case "response.output_text.delta", "response.reasoning_summary_text.delta",
		"response.function_call_arguments.delta", "response.custom_tool_call_input.delta":
		return true
	}
	return false
}

func timingProbeSSE(eventName, data string) string {
	if eventName == "" {
		return "data: " + data + "\n\n"
	}
	return "event: " + eventName + "\ndata: " + data + "\n\n"
}

const (
	timingProbeModel        = "claude-sonnet-4-5"
	timingProbeMessageStart = `{"type":"message_start","message":{"id":"msg_timing_probe","type":"message","role":"assistant","model":"claude-sonnet-4-5","content":[],"usage":{"input_tokens":12,"output_tokens":1}}}`
	timingProbeFinalDelta   = `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":42}}`
)

func timingProbeTerminal(index string) string {
	return timingProbeSSE("content_block_stop", `{"type":"content_block_stop","index":`+index+`}`) +
		timingProbeSSE("message_delta", timingProbeFinalDelta) +
		timingProbeSSE("message_stop", `{"type":"message_stop"}`)
}

func requireTimingProbeSuccess(t *testing.T, p *timingProbe) {
	t.Helper()
	res := p.finish()
	require.NoError(t, res.err)
	require.NotNil(t, res.result)
	require.True(t, res.result.Stream)
	require.Equal(t, 42, res.result.Usage.OutputTokens)
	require.NotNil(t, res.result.FirstTokenMs)
	require.Equal(t, 1, strings.Count(strings.Join(p.types(), ","), "response.completed"))
}

func TestResponsesStreamTimingProbeTextDeltaBeforeTerminal(t *testing.T) {
	for _, framing := range []struct {
		name     string
		model    string
		named    bool
		lineEnds string
	}{
		{"event_and_data_lf", timingProbeModel, true, "\n"},
		{"data_only_crlf", timingProbeModel, false, "\r\n"},
		// Production path: 5.5 models force adaptive thinking + output_config.effort.
		{"opus55_adaptive_effort", "claude-opus-5-5", true, "\n"},
	} {
		t.Run(framing.name, func(t *testing.T) {
			frame := func(name, data string) string {
				if !framing.named {
					name = ""
				}
				return strings.ReplaceAll(timingProbeSSE(name, data), "\n", framing.lineEnds)
			}
			p := startTimingProbe(t, `{"model":"`+framing.model+`","input":"hi","stream":true,"reasoning":{"effort":"xhigh"}}`)

			p.send(frame("message_start", timingProbeMessageStart))
			resp := <-p.headers
			require.NotNil(t, resp, "HTTP response headers never arrived")
			require.Equal(t, http.StatusOK, resp.StatusCode)
			require.Contains(t, resp.Header.Get("Content-Type"), "text/event-stream")
			p.waitFor("response.created", timingProbeType("response.created"))

			p.send(frame("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`))
			sentAt := p.send(frame("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hel"}}`))
			first := p.waitFor("first output_text.delta", timingProbeDelta("response.output_text.delta", "Hel"))
			p.requireNoTerminalYet()
			t.Logf("first delta upstream->client latency: %s", first.at.Sub(sentAt))

			// Hold the upstream open: a second delta must also arrive on its own.
			p.expectSilence("terminal event", timingProbeSilence, isTimingProbeTerminal)
			p.send(frame("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"lo"}}`))
			p.waitFor("second output_text.delta", timingProbeDelta("response.output_text.delta", "lo"))
			p.requireNoTerminalYet()

			p.send(strings.ReplaceAll(timingProbeTerminal("0"), "\n", framing.lineEnds))
			completed := p.waitFor("response.completed", timingProbeType("response.completed"))
			require.Equal(t, "Hello", gjson.Get(completed.data, "response.output.0.content.0.text").String())
			p.closeUpstream()
			requireTimingProbeSuccess(t, p)
		})
	}
}

func TestResponsesStreamTimingProbeThinkingDeltaBeforeTerminal(t *testing.T) {
	p := startTimingProbe(t, `{"model":"`+timingProbeModel+`","input":"hi","stream":true,"reasoning":{"effort":"high"}}`)
	p.send(timingProbeSSE("message_start", timingProbeMessageStart))
	p.waitFor("response.created", timingProbeType("response.created"))

	p.send(timingProbeSSE("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`))
	p.send(timingProbeSSE("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"Plan"}}`))
	p.waitFor("reasoning_summary_text.delta", timingProbeDelta("response.reasoning_summary_text.delta", "Plan"))
	p.requireNoTerminalYet()

	p.send(timingProbeSSE("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"sig"}}`) +
		timingProbeSSE("content_block_stop", `{"type":"content_block_stop","index":0}`) +
		timingProbeSSE("content_block_start", `{"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`) +
		timingProbeSSE("content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"Answer"}}`))
	p.waitFor("output_text.delta after thinking", timingProbeDelta("response.output_text.delta", "Answer"))
	p.requireNoTerminalYet()

	p.send(timingProbeTerminal("1"))
	p.waitFor("response.completed", timingProbeType("response.completed"))
	p.closeUpstream()
	requireTimingProbeSuccess(t, p)
}

// Characterization: when the upstream thinking block carries no thinking text
// (only a signature), the bridge has nothing visible to forward. The client
// sees output_item.added(reasoning) immediately and then silence until text.
// That silence is upstream content, not gateway buffering.
func TestResponsesStreamTimingProbeSignatureOnlyThinkingIsSilent(t *testing.T) {
	p := startTimingProbe(t, `{"model":"`+timingProbeModel+`","input":"hi","stream":true,"reasoning":{"effort":"high"}}`)
	p.send(timingProbeSSE("message_start", timingProbeMessageStart))
	p.waitFor("response.created", timingProbeType("response.created"))

	p.send(timingProbeSSE("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`))
	added := p.waitFor("reasoning output_item.added", timingProbeType("response.output_item.added"))
	require.Equal(t, "reasoning", gjson.Get(added.data, "item.type").String())

	p.send(timingProbeSSE("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"sig"}}`))
	p.expectSilence("visible delta during signature-only thinking", timingProbeSilence, timingProbeVisible)

	p.send(timingProbeSSE("content_block_stop", `{"type":"content_block_stop","index":0}`) +
		timingProbeSSE("content_block_start", `{"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`) +
		timingProbeSSE("content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"Answer"}}`))
	p.waitFor("output_text.delta", timingProbeDelta("response.output_text.delta", "Answer"))
	p.requireNoTerminalYet()

	p.send(timingProbeTerminal("1"))
	p.waitFor("response.completed", timingProbeType("response.completed"))
	p.closeUpstream()
	requireTimingProbeSuccess(t, p)
}

// The Codex custom tool path routes every event through the client tool
// restorer. Text and canonical {"input": ...} arguments must still stream.
func TestResponsesStreamTimingProbeClientToolRestorerStreams(t *testing.T) {
	body := `{"model":"` + timingProbeModel + `","input":"hi","stream":true,"tools":[{"type":"custom","name":"apply_patch","description":"patch","format":{"type":"text"}}]}`
	p := startTimingProbe(t, body)
	p.send(timingProbeSSE("message_start", timingProbeMessageStart))
	p.waitFor("response.created", timingProbeType("response.created"))

	p.send(timingProbeSSE("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`) +
		timingProbeSSE("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Editing"}}`))
	p.waitFor("output_text.delta with restorer active", timingProbeDelta("response.output_text.delta", "Editing"))
	p.requireNoTerminalYet()

	p.send(timingProbeSSE("content_block_stop", `{"type":"content_block_stop","index":0}`) +
		timingProbeSSE("content_block_start", `{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"toolu_probe","name":"apply_patch","input":{}}}`) +
		timingProbeSSE("content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"input\":\"*** Begin Patch\\n"}}`))
	added := p.waitFor("custom tool output_item.added", func(ev timingProbeEvent) bool {
		return ev.typ == "response.output_item.added" && gjson.Get(ev.data, "item.type").String() == "custom_tool_call"
	})
	require.Equal(t, "apply_patch", gjson.Get(added.data, "item.name").String())
	p.waitFor("custom_tool_call_input.delta", func(ev timingProbeEvent) bool {
		return ev.typ == "response.custom_tool_call_input.delta" && strings.Contains(gjson.Get(ev.data, "delta").String(), "*** Begin Patch")
	})
	p.requireNoTerminalYet()

	p.send(timingProbeSSE("content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"*** End Patch\"}"}}`) +
		timingProbeSSE("content_block_stop", `{"type":"content_block_stop","index":1}`) +
		timingProbeSSE("message_delta", `{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":42}}`) +
		timingProbeSSE("message_stop", `{"type":"message_stop"}`))
	p.waitFor("response.completed", timingProbeType("response.completed"))
	p.closeUpstream()
	requireTimingProbeSuccess(t, p)
}

// Negative control: the probe must detect a writer that buffers the body.
// With the buffering middleware nothing reaches the client while the upstream
// terminal is withheld; the whole stream lands at once after completion.
func TestResponsesStreamTimingProbeDetectsBufferingWriter(t *testing.T) {
	p := startTimingProbe(t, `{"model":"`+timingProbeModel+`","input":"hi","stream":true}`, timingProbeBufferingMiddleware)
	p.send(timingProbeSSE("message_start", timingProbeMessageStart) +
		timingProbeSSE("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`) +
		timingProbeSSE("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hel"}}`))
	p.expectSilence("any SSE event through a buffering writer", timingProbeSilence, func(timingProbeEvent) bool { return true })
	require.Empty(t, p.seen)

	releasedAt := p.send(timingProbeTerminal("0"))
	p.closeUpstream()
	delta := p.waitFor("buffered delta", timingProbeDelta("response.output_text.delta", "Hel"))
	require.False(t, delta.at.Before(releasedAt), "buffered delta must not arrive before the terminal was released")
	requireTimingProbeSuccess(t, p)
}

// Characterization: a Responses request without stream:true takes the
// buffered branch by design, so the client receives nothing until the
// upstream terminal event. A proxy or client that drops "stream" produces
// exactly the "looks non-streaming" symptom.
func TestResponsesStreamTimingProbeMissingStreamFlagIsBuffered(t *testing.T) {
	p := startTimingProbe(t, `{"model":"`+timingProbeModel+`","input":"hi"}`)
	p.send(timingProbeSSE("message_start", timingProbeMessageStart) +
		timingProbeSSE("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`) +
		timingProbeSSE("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hel"}}`))
	p.expectSilence("any byte for a non-stream request", timingProbeSilence, func(timingProbeEvent) bool { return true })
	require.Empty(t, p.seen)

	p.send(timingProbeTerminal("0"))
	p.closeUpstream()
	raw := p.waitFor("buffered JSON body", timingProbeType("raw"))
	require.Equal(t, "Hel", gjson.Get(raw.data, "output.0.content.0.text").String())
	res := p.finish()
	require.NoError(t, res.err)
	require.NotNil(t, res.result)
	require.False(t, res.result.Stream)
	require.Nil(t, res.result.FirstTokenMs)
}
