package service

import (
	"context"
	"errors"
)

// TryEnterAccountWaitQueue reports an actual reservation. The legacy
// IncrementAccountWaitCount treats cache failures as admission, which cannot
// safely be paired with a decrement of the shared counter.
func (s *ConcurrencyService) TryEnterAccountWaitQueue(ctx context.Context, accountID int64, maxWaiting int) (bool, error) {
	if maxWaiting <= 0 {
		return false, nil
	}
	if s == nil || s.cache == nil {
		return false, errors.New("account wait queue is unavailable")
	}
	return s.cache.IncrementAccountWaitCount(ctx, accountID, maxWaiting)
}
