package service

import (
	"context"
	"errors"
	"time"
)

type AccountPerformance struct {
	ID             int64    `json:"id"`
	Name           string   `json:"name"`
	Model          string   `json:"model"`
	EffectiveModel *string  `json:"effective_model"`
	Requests       int64    `json:"requests"`
	Samples        int64    `json:"samples"`
	P50            *float64 `json:"p50"`
	P95            *float64 `json:"p95"`
	P99            *float64 `json:"p99"`
	TPS            *float64 `json:"tps"`
	TPSSamples     int64    `json:"tps_samples"`
	Cache          *float64 `json:"cache"`
	CacheSamples   int64    `json:"cache_samples"`
	Retries        int64    `json:"retries"`
	RetryRate      *float64 `json:"retry_rate"`
	Streams        int64    `json:"streams"`
	Interruptions  int64    `json:"interruptions"`
	InterruptRate  *float64 `json:"interrupt_rate"`
	UpstreamErrors int64    `json:"upstream_errors"`
}

func performanceRate(count, total int64) *float64 {
	if total <= 0 || count < 0 || count > total {
		return nil
	}
	rate := 100 * float64(count) / float64(total)
	return &rate
}

type SlowSample struct {
	ID        int64     `json:"id"`
	CreatedAt time.Time `json:"created_at"`
	First     int       `json:"first_ms"`
	Retry     int       `json:"retry_ms"`
	Body      *int64    `json:"body_ms"`
	Queue     *int64    `json:"queue_ms"`
	Headers   *int64    `json:"headers_ms"`
	Visible   *int64    `json:"visible_ms"`
}

type PerformanceReport struct {
	Rows []AccountPerformance `json:"rows"`
	Slow []SlowSample         `json:"slow"`
}

func (s *UsageService) Performance(ctx context.Context, since time.Time, account int64, model string) (PerformanceReport, error) {
	reader, ok := s.usageRepo.(interface {
		Performance(context.Context, time.Time, int64, string) (PerformanceReport, error)
	})
	if !ok {
		return PerformanceReport{}, errors.New("performance query unavailable")
	}
	report, err := reader.Performance(ctx, since, account, model)
	if err != nil {
		return PerformanceReport{}, err
	}
	for i := range report.Rows {
		row := &report.Rows[i]
		row.RetryRate = performanceRate(row.Retries, row.Requests)
		row.InterruptRate = performanceRate(row.Interruptions, row.Streams)
	}
	return report, nil
}
