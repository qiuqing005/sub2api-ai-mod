package service

import (
	"maps"
	"sync"
	"time"
)

// Seen = Disabled + Ineligible + Applicable. Hit rate is Hits / Applicable;
// an empty denominator is unknown. Reused is a subset of Hits. Durations
// cover the local optimization only, never the upstream wait.
type CodexOptimizationCounts struct {
	Seen       uint64            `json:"seen"`
	Applicable uint64            `json:"applicable"`
	Hits       uint64            `json:"hits"`
	Reused     uint64            `json:"reused"`
	Disabled   uint64            `json:"disabled"`
	Ineligible uint64            `json:"ineligible"`
	Fallbacks  uint64            `json:"fallbacks"`
	Failures   uint64            `json:"failures"`
	ElapsedNS  int64             `json:"elapsed_ns"`
	InputBytes int64             `json:"input_bytes"`
	SavedBytes int64             `json:"saved_bytes"`
	Reasons    map[string]uint64 `json:"reasons"`
}

type CodexOptimizationBucket struct {
	MinBytes    int64                   `json:"min_bytes"`
	Segment     CodexOptimizationCounts `json:"segment"`
	Compression CodexOptimizationCounts `json:"compression"`
	RustScan    CodexOptimizationCounts `json:"rust_scan"`
	RustDecode  CodexOptimizationCounts `json:"rust_decode"`
}

type CodexOptimizationSnapshot struct {
	SampledAt time.Time                 `json:"sampled_at"`
	Buckets   []CodexOptimizationBucket `json:"buckets"`
	Resources CodexCompressionResources `json:"resources"`
}

var codexBucketMin = [...]int64{0, nativeJSONMin, largeOpenAIRequestBytes, segmentMinBytes, segmentZstdWindow, 32 << 20, 64 << 20}

type codexMetricBucket struct {
	mu sync.Mutex
	CodexOptimizationBucket
}

var codexMetrics [len(codexBucketMin)]codexMetricBucket

func codexBucket(size int64) *codexMetricBucket {
	i := len(codexBucketMin) - 1
	for i > 0 && size < codexBucketMin[i] {
		i--
	}
	return &codexMetrics[i]
}

type codexOutcome uint8

const (
	codexIneligible codexOutcome = iota
	codexDisabled
	codexFallback
	codexFailure
	codexHit
	codexReused
)

// Call sites supply fixed reasons only. InputBytes counts successful inputs;
// saved bytes are borrowed bytes for segments and signed wire savings for
// compression. Native scans/decodes don't change the wire size.
func (b *codexMetricBucket) record(m *CodexOptimizationCounts, outcome codexOutcome, reason string, elapsed time.Duration, input, saved int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	m.Seen++
	m.ElapsedNS += elapsed.Nanoseconds()
	switch outcome {
	case codexDisabled:
		m.Disabled++
	case codexIneligible:
		m.Ineligible++
	case codexFallback:
		m.Applicable++
		m.Fallbacks++
	case codexFailure:
		m.Applicable++
		m.Failures++
	case codexHit, codexReused:
		m.Applicable++
		m.Hits++
		m.InputBytes += input
		m.SavedBytes += saved
		if outcome == codexReused {
			m.Reused++
		}
	}
	if reason != "" {
		if m.Reasons == nil {
			m.Reasons = make(map[string]uint64)
		}
		m.Reasons[reason]++
	}
}

// SnapshotCodexOptimizations returns process totals. Buckets are sorted by
// inclusive lower bound. Each denominator counts its own decisions: one
// segment plan per HTTP forward, one compression per final wire attempt,
// one Rust scan per ingress parse and one decode per dispatched JSON block.
func SnapshotCodexOptimizations() CodexOptimizationSnapshot {
	now := time.Now()
	s := CodexOptimizationSnapshot{SampledAt: now, Resources: snapshotCodexCompressionResources(now)}
	s.Buckets = make([]CodexOptimizationBucket, len(codexMetrics))
	for i := range codexMetrics {
		b := &codexMetrics[i]
		b.mu.Lock()
		row := b.CodexOptimizationBucket
		row.MinBytes = codexBucketMin[i]
		for _, m := range []*CodexOptimizationCounts{&row.Segment, &row.Compression, &row.RustScan, &row.RustDecode} {
			m.Reasons = maps.Clone(m.Reasons)
		}
		b.mu.Unlock()
		s.Buckets[i] = row
	}
	return s
}

func codexRustDisposition(n int) (codexOutcome, string) {
	switch {
	case !extensionEnabled(extRustCore):
		return codexDisabled, "disabled"
	case n < nativeJSONMin:
		return codexIneligible, "below_threshold"
	case !nativeCoreReady:
		return codexFallback, "unavailable"
	default:
		return codexHit, ""
	}
}

// Keep ingress scan attribution local: unrelated JSON probes and nested
// slices would otherwise multiply the denominator of a single request.
func codexIngressMayEscape(body []byte) (mayEscape, rustHit bool) {
	size := int64(len(body))
	b := codexBucket(size)
	result, reason := codexRustDisposition(len(body))
	var elapsed time.Duration
	if result == codexHit {
		start := time.Now()
		plain := nativeNoUnicode(body)
		elapsed = time.Since(start)
		if plain {
			b.record(&b.RustScan, codexHit, "", elapsed, size, 0)
			return false, true
		}
		result, reason = codexFallback, "needs_go_scan"
	}
	b.record(&b.RustScan, result, reason, elapsed, size, 0)
	return goJSONMayEscapePlainASCII(body), false
}
