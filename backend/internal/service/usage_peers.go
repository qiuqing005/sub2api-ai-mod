package service

import (
	"context"
	"errors"
	"time"
)

type UsagePeer struct {
	ID              int64     `json:"id"`
	CreatedAt       time.Time `json:"created_at"`
	FirstTokenMs    *int      `json:"first_token_ms"`
	RetryCount      int       `json:"retry_count"`
	RetryDurationMs int       `json:"retry_duration_ms"`
}

func (s *UsageService) UsageConnection(ctx context.Context, id int64) (*TrafficEvent, error) {
	repo, ok := s.usageRepo.(interface {
		UsageConnection(context.Context, int64) (*TrafficEvent, error)
	})
	if !ok {
		return nil, errors.New("usage connection unavailable")
	}
	return repo.UsageConnection(ctx, id)
}

func (s *UsageService) RecentUsagePeers(ctx context.Context, id int64) ([]UsagePeer, error) {
	repo, ok := s.usageRepo.(interface {
		RecentUsagePeers(context.Context, int64) ([]UsagePeer, error)
	})
	if !ok {
		return nil, errors.New("usage comparison unavailable")
	}
	return repo.RecentUsagePeers(ctx, id)
}
