//go:build capacityprobe

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

const maxErrorBody = 4096

type requestResult struct {
	Index             int     `json:"index"`
	Status            int     `json:"status"`
	StartOffsetMS     float64 `json:"start_offset_ms"`
	GotConnMS         float64 `json:"got_conn_ms,omitempty"`
	WroteRequestMS    float64 `json:"wrote_request_ms,omitempty"`
	HeadersMS         float64 `json:"headers_ms,omitempty"`
	FirstEventMS      float64 `json:"first_event_ms,omitempty"`
	FirstTextMS       float64 `json:"first_text_ms,omitempty"`
	TotalMS           float64 `json:"total_ms,omitempty"`
	ReusedConnection  bool    `json:"reused_connection"`
	Completed         bool    `json:"completed"`
	EventCount        int     `json:"event_count"`
	UpstreamRequestID string  `json:"upstream_request_id,omitempty"`
	Error             string  `json:"error,omitempty"`
}

type metric struct {
	Min    *float64 `json:"min"`
	Median *float64 `json:"median"`
	P95    *float64 `json:"p95"`
	Max    *float64 `json:"max"`
}

type report struct {
	BatchID        string            `json:"batch_id"`
	StartedAt      string            `json:"started_at"`
	AccountID      int64             `json:"account_id"`
	Model          string            `json:"model"`
	Level          int               `json:"level"`
	WallMS         float64           `json:"wall_ms"`
	SuccessCount   int               `json:"success_count"`
	FailureCount   int               `json:"failure_count"`
	StatusCounts   map[string]int    `json:"status_counts"`
	LaunchSpreadMS float64           `json:"launch_spread_ms"`
	MetricsMS      map[string]metric `json:"metrics_ms"`
	Results        []requestResult   `json:"results"`
}

func roundMS(d time.Duration) float64 {
	return float64(d.Microseconds()) / 1000
}

func decodeObjectEnv(name string) (map[string]any, error) {
	encoded := strings.TrimSpace(os.Getenv(name))
	if encoded == "" {
		return nil, fmt.Errorf("%s is required", name)
	}
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return nil, fmt.Errorf("decode %s: %w", name, err)
	}
	var object map[string]any
	if err := json.Unmarshal(raw, &object); err != nil {
		return nil, fmt.Errorf("parse %s: %w", name, err)
	}
	return object, nil
}

func prepareCanonicalIdentity(version string) {
	version = service.NormalizeCodexClientVersion(version)
	if version == "" {
		return
	}
	ua := openai.SetCodexUserAgentVersion(service.DefaultOpenAICodexUserAgent, version)
	if ua != "" {
		service.SetCodexCanonicalUserAgentResolver(func() string { return ua })
	}
}

func newRequest(
	ctx context.Context,
	account *service.Account,
	model string,
	batchID string,
	index int,
) (*http.Request, error) {
	clientHeaders := make(http.Header)
	clientHeaders.Set("session-id", batchID)
	requestHeaders := make(http.Header)
	requestHeaders.Set("accept", "text/event-stream")
	requestHeaders.Set("content-type", "application/json")
	requestHeaders.Set("authorization", "Bearer "+account.GetOpenAIAccessToken())
	requestHeaders.Set("x-codex-turn-metadata", "{}")
	body := map[string]any{
		"input": []map[string]any{{
			"role": "user",
			"content": []map[string]any{{
				"type": "input_text",
				"text": fmt.Sprintf("Reply with exactly OK. Probe %02d.", index),
			}},
		}},
		"instructions":      "Return exactly OK and nothing else.",
		"reasoning":         map[string]any{"effort": "low"},
		"max_output_tokens": 16,
		"stream":            true,
		"store":             false,
		"client_metadata":   map[string]any{},
	}
	url, _ := service.PrepareCodexCapacityProbeRequest(account, clientHeaders, requestHeaders, body, model)
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	request.Host = "chatgpt.com"
	request.Header = requestHeaders
	return request.WithContext(service.WithHTTPUpstreamProfile(request.Context(), service.HTTPUpstreamProfileOpenAI)), nil
}

func runOne(
	ctx context.Context,
	upstream service.HTTPUpstream,
	account *service.Account,
	model string,
	level int,
	batchID string,
	index int,
	batchStart time.Time,
) requestResult {
	started := time.Now()
	result := requestResult{Index: index, StartOffsetMS: roundMS(started.Sub(batchStart))}
	request, err := newRequest(ctx, account, model, batchID, index)
	if err != nil {
		result.Error = err.Error()
		return result
	}
	trace := &httptrace.ClientTrace{
		GotConn: func(info httptrace.GotConnInfo) {
			result.GotConnMS = roundMS(time.Since(started))
			result.ReusedConnection = info.Reused
		},
		WroteRequest: func(httptrace.WroteRequestInfo) {
			result.WroteRequestMS = roundMS(time.Since(started))
		},
		GotFirstResponseByte: func() {
			result.HeadersMS = roundMS(time.Since(started))
		},
	}
	request = request.WithContext(httptrace.WithClientTrace(request.Context(), trace))
	response, err := upstream.Do(request, "", account.ID, level)
	if err != nil {
		result.TotalMS = roundMS(time.Since(started))
		result.Error = err.Error()
		return result
	}
	defer response.Body.Close()
	result.Status = response.StatusCode
	result.UpstreamRequestID = strings.TrimSpace(response.Header.Get("x-request-id"))
	if result.HeadersMS == 0 {
		result.HeadersMS = roundMS(time.Since(started))
	}
	if response.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(response.Body, maxErrorBody))
		result.TotalMS = roundMS(time.Since(started))
		result.Error = strings.TrimSpace(string(body))
		return result
	}

	scanner := bufio.NewScanner(response.Body)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "" || data == "[DONE]" {
			continue
		}
		elapsed := roundMS(time.Since(started))
		if result.FirstEventMS == 0 {
			result.FirstEventMS = elapsed
		}
		result.EventCount++
		var event struct {
			Type  string `json:"type"`
			Error any    `json:"error"`
		}
		if err := json.Unmarshal([]byte(data), &event); err != nil {
			continue
		}
		if event.Type == "response.output_text.delta" && result.FirstTextMS == 0 {
			result.FirstTextMS = elapsed
		}
		switch event.Type {
		case "response.completed":
			result.Completed = true
		case "response.failed", "error":
			encoded, _ := json.Marshal(event.Error)
			result.Error = string(encoded)
		}
	}
	if err := scanner.Err(); err != nil && result.Error == "" {
		result.Error = err.Error()
	}
	result.TotalMS = roundMS(time.Since(started))
	if result.Status == http.StatusOK && !result.Completed && result.Error == "" {
		result.Error = "stream ended without response.completed"
	}
	return result
}

func summarize(values []float64) metric {
	if len(values) == 0 {
		return metric{}
	}
	sort.Float64s(values)
	min, max := values[0], values[len(values)-1]
	median := values[len(values)/2]
	if len(values)%2 == 0 {
		median = (values[len(values)/2-1] + values[len(values)/2]) / 2
	}
	p95 := values[(95*len(values)+99)/100-1]
	return metric{Min: &min, Median: &median, P95: &p95, Max: &max}
}

func collect(results []requestResult, field func(requestResult) float64) metric {
	values := make([]float64, 0, len(results))
	for _, result := range results {
		if value := field(result); value > 0 {
			values = append(values, value)
		}
	}
	return summarize(values)
}

func main() {
	var level int
	var accountID int64
	var model, version string
	var timeout time.Duration
	flag.IntVar(&level, "level", 0, "concurrent requests")
	flag.Int64Var(&accountID, "account-id", 0, "Sub2API account id")
	flag.StringVar(&model, "model", "gpt-5.4", "upstream model")
	flag.StringVar(&version, "client-version", "", "runtime Codex client version")
	flag.DurationVar(&timeout, "timeout", 120*time.Second, "per-request timeout")
	flag.Parse()
	if level < 1 || accountID < 1 {
		fmt.Fprintln(os.Stderr, "level and account-id must be positive")
		os.Exit(2)
	}
	credentials, err := decodeObjectEnv("CODEX_PROBE_CREDENTIALS_B64")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	extra, err := decodeObjectEnv("CODEX_PROBE_EXTRA_B64")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	account := &service.Account{
		ID:          accountID,
		Platform:    service.PlatformOpenAI,
		Type:        service.AccountTypeOAuth,
		Credentials: credentials,
		Extra:       extra,
		Concurrency: level,
		Status:      service.StatusActive,
		Schedulable: true,
	}
	if account.GetOpenAIAccessToken() == "" || account.GetChatGPTAccountID() == "" {
		fmt.Fprintln(os.Stderr, errors.New("selected account lacks required OpenAI credentials"))
		os.Exit(2)
	}
	prepareCanonicalIdentity(version)
	// Warm the only lazy account cache before concurrent reads.
	account.ApplyHeaderOverrides(context.Background(), make(http.Header))
	upstream := repository.NewHTTPUpstream(nil)
	batchID := strconv.FormatInt(time.Now().UTC().UnixMilli(), 10)
	startedAt := time.Now().UTC()
	batchStart := time.Now()
	start := make(chan struct{})
	ready := sync.WaitGroup{}
	ready.Add(level)
	results := make([]requestResult, level)
	workers := sync.WaitGroup{}
	workers.Add(level)
	for index := 1; index <= level; index++ {
		go func(index int) {
			defer workers.Done()
			ready.Done()
			<-start
			ctx, cancel := context.WithTimeout(context.Background(), timeout)
			defer cancel()
			results[index-1] = runOne(ctx, upstream, account, model, level, batchID, index, batchStart)
		}(index)
	}
	ready.Wait()
	batchStart = time.Now()
	close(start)
	workers.Wait()
	wallMS := roundMS(time.Since(batchStart))

	statusCounts := map[string]int{}
	successes := 0
	minOffset, maxOffset := results[0].StartOffsetMS, results[0].StartOffsetMS
	for _, result := range results {
		statusCounts[strconv.Itoa(result.Status)]++
		if result.Status == http.StatusOK && result.Completed && result.Error == "" {
			successes++
		}
		if result.StartOffsetMS < minOffset {
			minOffset = result.StartOffsetMS
		}
		if result.StartOffsetMS > maxOffset {
			maxOffset = result.StartOffsetMS
		}
	}
	output := report{
		BatchID: batchID, StartedAt: startedAt.Format(time.RFC3339Nano), AccountID: accountID,
		Model: model, Level: level, WallMS: wallMS, SuccessCount: successes,
		FailureCount: level - successes, StatusCounts: statusCounts,
		LaunchSpreadMS: maxOffset - minOffset,
		MetricsMS: map[string]metric{
			"got_conn":    collect(results, func(r requestResult) float64 { return r.GotConnMS }),
			"headers":     collect(results, func(r requestResult) float64 { return r.HeadersMS }),
			"first_event": collect(results, func(r requestResult) float64 { return r.FirstEventMS }),
			"first_text":  collect(results, func(r requestResult) float64 { return r.FirstTextMS }),
			"total":       collect(results, func(r requestResult) float64 { return r.TotalMS }),
		},
		Results: results,
	}
	encoded, _ := json.Marshal(output)
	fmt.Println(string(encoded))
	if successes != level {
		os.Exit(1)
	}
}
