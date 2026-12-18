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

// The ledger survives traffic retention. A receipt-only response has no
// fabricated event, duration or status code.
type UsageInspectionConnection struct {
	*TrafficEvent
	Settlement *UsageInspectionSettlement `json:"settlement,omitempty"`
}

type UsageInspectionSettlement struct {
	FailedRequestSettlement
	Status string `json:"status"`
}

func (s *UsageService) UsageConnection(ctx context.Context, id int64) (*UsageInspectionConnection, error) {
	repo, ok := s.usageRepo.(interface {
		UsageConnection(context.Context, int64) (*TrafficEvent, error)
	})
	if !ok {
		return nil, errors.New("usage connection unavailable")
	}
	event, err := repo.UsageConnection(ctx, id)
	if err != nil && !errors.Is(err, ErrTrafficConnectionMissing) && !errors.Is(err, ErrTrafficConnectionAmbiguous) {
		return nil, err
	}
	if err != nil {
		event = nil
	}
	result := &UsageInspectionConnection{TrafficEvent: event}
	if ledger, ok := s.usageRepo.(interface {
		UsageInspectionSettlement(context.Context, int64) (*UsageInspectionSettlement, error)
	}); ok {
		receipt, readErr := ledger.UsageInspectionSettlement(ctx, id)
		if readErr != nil {
			if event == nil || ctx.Err() != nil {
				return nil, readErr
			}
			// An unavailable ledger must not hide independent timing data.
		} else if receipt != nil {
			result.Settlement = receipt
			return result, nil
		}
	}
	if err != nil {
		return nil, err
	}
	return result, nil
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
