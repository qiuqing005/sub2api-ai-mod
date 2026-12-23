package service

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/gin-gonic/gin"
)

var errResponsesClientDisconnected = errors.New("responses client disconnected")
var errResponsesMissingTerminal = errors.New("upstream stream missing terminal event")

// Share parsing, idle limits and bounded usage draining between both Responses modes.
// Only the scanner goroutine reads upstream; all client writes stay on this goroutine.
func (s *GatewayService) consumeResponsesAnthropicStream(
	c *gin.Context, body io.ReadCloser,
	process func(*apicompat.AnthropicStreamEvent, bool) error,
	heartbeat func() error,
) (disconnected bool, err error) {
	maxLine := defaultMaxLineSize
	var interval, keepalive time.Duration
	if s.cfg != nil {
		if s.cfg.Gateway.MaxLineSize > 0 {
			maxLine = s.cfg.Gateway.MaxLineSize
		}
		interval = time.Duration(s.cfg.Gateway.StreamDataIntervalTimeout) * time.Second
		keepalive = time.Duration(s.cfg.Gateway.StreamKeepaliveInterval) * time.Second
	}
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 0, 64*1024), maxLine)
	scanner.Split(newBoundedSSESplit(s.cfg, maxLine, nil))
	pump := newAnthropicNativeLinePump(scanner, interval, s.cfg)
	defer pump.stop()
	defer body.Close()
	var idle <-chan time.Time
	if pump.timer != nil {
		idle = pump.timer.C
	}
	var beat <-chan time.Time
	if heartbeat != nil && keepalive > 0 {
		ticker := time.NewTicker(keepalive)
		defer ticker.Stop()
		beat = ticker.C
	}
	var canceled <-chan struct{}
	if c != nil && c.Request != nil {
		canceled = c.Request.Context().Done()
	}
	var drainTimer *time.Timer
	var drain <-chan time.Time
	defer func() {
		if drainTimer != nil {
			drainTimer.Stop()
		}
	}()
	markDisconnected := func() {
		if disconnected {
			return
		}
		disconnected = true
		canceled, beat = nil, nil
		if heartbeat == nil && c != nil && c.Request != nil {
			if policy, managed := nonStreamDrainPolicyFromContext(c.Request.Context()); managed {
				// The transport owns the entire budget, including header wait.
				// When disabled, stop reading but process already queued usage.
				if policy == nil {
					_ = body.Close()
				}
				return
			}
		}
		drainTimer = time.NewTimer(postUsageBillingTimeout)
		drain = drainTimer.C
		pump.enableInterval(anthropicCompatDisconnectDrainInterval)
		if pump.timer != nil {
			idle = pump.timer.C
		}
	}
	var payload strings.Builder
	observer := upstreamResponseModelObserverFromContext(c)
	var restorer *toolNameStreamRestorer
	if c != nil && heartbeat != nil {
		restorer = newToolNameStreamRestorer(toolNameRewriteFromContext(c))
	}
	drainCarry := func() error {
		if restorer == nil || len(restorer.carry) == 0 || disconnected || !c.Writer.Written() {
			return nil
		}
		for _, raw := range restorer.flush() {
			var event apicompat.AnthropicStreamEvent
			if err := json.Unmarshal(raw, &event); err != nil {
				return err
			}
			if err := process(&event, false); err != nil {
				return err
			}
		}
		return nil
	}
	defer func() {
		if err != nil && !disconnected {
			if carryErr := drainCarry(); carryErr != nil {
				disconnected = errors.Is(carryErr, errResponsesClientDisconnected)
				err = errors.Join(err, carryErr)
			}
		}
	}()
	var eventName string
	started, terminalUsage, terminalReason, stopped := false, false, false, false
	dispatch := func() error {
		if canceled != nil {
			select {
			case <-canceled:
				markDisconnected()
			default:
			}
		}
		if payload.Len() == 0 {
			eventName = ""
			return nil
		}
		rawPayload := payload.String()
		if observer != nil {
			observer.ObserveAnthropic([]byte(rawPayload))
		}
		payload.Reset()
		var frames [2][]byte
		frames[0] = streamEventBytes(rawPayload)
		MarkClaudeRefusalPayload(c, "", frames[0], nil)
		n := 1
		if restorer != nil {
			n = restorer.restoreInto(frames[0], &frames)
		}
		name := eventName
		eventName = ""
		for _, frame := range frames[:n] {
			var event apicompat.AnthropicStreamEvent
			if err := json.Unmarshal(frame, &event); err != nil {
				return errors.New("invalid upstream SSE JSON")
			}
			if event.Type == "" {
				event.Type = name
			}
			if event.Type == "error" {
				return &sseStreamErrorEventError{RawData: rawPayload}
			}
			if event.Type == "message_start" && event.Message != nil {
				if started {
					return errors.New("duplicate upstream message_start")
				}
				started = true
			}
			if event.Type == "message_delta" && event.Usage != nil {
				terminalUsage = true
			}
			if event.Type == "message_delta" && event.Delta != nil && event.Delta.StopReason != "" {
				terminalReason = true
				if err := drainCarry(); err != nil {
					if !errors.Is(err, errResponsesClientDisconnected) {
						return err
					}
					markDisconnected()
				}
			}
			if event.Type == "message_stop" {
				if !started || !terminalUsage || !terminalReason {
					return errors.New("upstream stream ended without final usage or stop reason")
				}
				stopped = true
			}
			if err := process(&event, disconnected); err != nil {
				if !errors.Is(err, errResponsesClientDisconnected) {
					return err
				}
				markDisconnected()
			}
		}
		return nil
	}
	finishTerminal := func() (bool, error) {
		if err := dispatch(); err != nil {
			return false, err
		}
		if !stopped && started && terminalUsage && terminalReason {
			if err := process(&apicompat.AnthropicStreamEvent{Type: "message_stop"}, disconnected); err != nil {
				if !errors.Is(err, errResponsesClientDisconnected) {
					return false, err
				}
				markDisconnected()
			}
			stopped = true
		}
		return stopped, nil
	}
	for {
		select {
		case <-canceled:
			markDisconnected()
		case <-drain:
			return true, fmt.Errorf("stream usage drain timeout: %w", context.Canceled)
		case <-idle:
			// A valid final event need not be followed by a blank line or EOF.
			if done, err := finishTerminal(); done || err != nil {
				return disconnected, err
			}
			return disconnected, errAnthropicNativeStreamIdle
		case <-beat:
			if err := heartbeat(); err != nil {
				markDisconnected()
			}
		case ev, ok := <-pump.events:
			if !ok {
				if done, err := finishTerminal(); done || err != nil {
					return disconnected, err
				}
				return disconnected, fmt.Errorf("%w: %w", errResponsesMissingTerminal, io.ErrUnexpectedEOF)
			}
			// Match the pump's normal consumer: dequeue returns the byte budget.
			_, _ = pump.deliver(ev, true)
			if ev.err != nil {
				// Preserve valid terminal events on a late disconnect, but never
				// override an explicit transport limit rejection with success.
				if !errors.Is(ev.err, errSSETransportLimit) && !errors.Is(ev.err, bufio.ErrTooLong) {
					if done, err := finishTerminal(); done || err != nil {
						return disconnected, err
					}
				}
				return disconnected, fmt.Errorf("upstream stream read failed: %w", ev.err)
			}
			line := strings.TrimSuffix(ev.line, "\r")
			if line == "" {
				if err := dispatch(); err != nil {
					return disconnected, err
				}
				if stopped {
					return disconnected, nil
				}
				continue
			}
			if value, ok := parseAnthropicSSEField(line, "event"); ok {
				eventName = value
			} else if value, ok := parseAnthropicSSEField(line, "data"); ok {
				if payload.Len()+len(value)+1 > maxLine {
					return disconnected, fmt.Errorf("upstream SSE event too large: %w", bufio.ErrTooLong)
				}
				if payload.Len() > 0 {
					payload.WriteByte('\n')
				}
				payload.WriteString(value)
			}
		}
	}
}

func flushResponsesWriter(c *gin.Context) error {
	return httputil.FlushGin(c.Writer)
}

func responsesAnthropicHasOutput(event *apicompat.AnthropicStreamEvent) bool {
	if event.Type == "content_block_delta" && event.Delta != nil {
		return event.Delta.Text != "" || event.Delta.Thinking != "" || event.Delta.PartialJSON != ""
	}
	if event.Type == "content_block_start" && event.ContentBlock != nil {
		b := event.ContentBlock
		return b.Text != "" || b.Thinking != "" || b.Type == "tool_use" || b.Type == "server_tool_use"
	}
	return false
}

func markResponsesStreamFailure(c *gin.Context, state *apicompat.AnthropicEventToResponsesState, restorer *apicompat.ResponsesClientToolStreamRestorer, disconnected bool, err error) {
	code, message, status := "upstream_stream_error", "Upstream stream ended before completion", http.StatusBadGateway
	if disconnected {
		code, message, status = "client_gone", "Client disconnected before completion", 499
	} else if errors.Is(err, errAnthropicNativeStreamIdle) {
		code, message, status = "stream_timeout", "Upstream stream timed out", http.StatusGatewayTimeout
	} else if errors.Is(err, bufio.ErrTooLong) {
		code, message = "response_too_large", "Upstream SSE event exceeded the configured size limit"
	} else if errors.Is(err, errResponsesMissingTerminal) {
		code, message = "stream_incomplete", "Upstream stream ended without a terminal event"
	} else if strings.HasPrefix(err.Error(), "upstream stream read failed:") {
		code, message = "stream_read_error", "Upstream stream disconnected before completion"
	}
	MarkOpsStreamError(c, code, message, status)
	if !disconnected {
		writeAnthropicCompatResponsesStreamFailure(c, state, restorer, &anthropicCompatStreamFailure{
			err: err, errType: code, message: message,
		})
	}
}
