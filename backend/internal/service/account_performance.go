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
	Requests       int64    `json:"requests"`
	Samples        int64    `json:"samples"`
	P50            *float64 `json:"p50"`
	P95            *float64 `json:"p95"`
	P99            *float64 `json:"p99"`
	TPS            *float64 `json:"tps"`
	Cache          *float64 `json:"cache"`
	Retries        int64    `json:"retries"`
	UpstreamErrors int64    `json:"upstream_errors"`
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
	return reader.Performance(ctx, since, account, model)
}
