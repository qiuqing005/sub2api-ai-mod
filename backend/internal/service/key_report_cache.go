package service

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/redis/go-redis/v9"
	"golang.org/x/sync/singleflight"
)

const keyReportCacheIO = 100 * time.Millisecond

type keyReportCache struct {
	redis  *redis.Client
	prefix string
	ttl    time.Duration
	flight singleflight.Group
	retry  atomic.Int64
}

func ProvideUsageService(repo UsageLogRepository, users UserRepository, ent *dbent.Client, invalidator APIKeyAuthCacheInvalidator, rdb *redis.Client, cfg *config.Config) *UsageService {
	s := NewUsageService(repo, users, ent, invalidator)
	if rdb != nil && cfg != nil && cfg.Dashboard.Enabled && cfg.Dashboard.StatsFreshTTLSeconds > 0 {
		s.reports = &keyReportCache{
			redis:  rdb.WithTimeout(keyReportCacheIO),
			prefix: strings.TrimSuffix(cfg.Dashboard.KeyPrefix, ":") + ":usage:key-report:v1:",
			ttl:    time.Duration(min(cfg.Dashboard.StatsFreshTTLSeconds, 15)) * time.Second,
		}
	}
	return s
}

func reportKey(kind string, userID, keyID int64, start, end time.Time) string {
	return fmt.Sprintf("%s:%d:%d:%s:%s:%s:%s", kind, userID, keyID, start.Location(), start.Format(time.RFC3339Nano), end.Location(), end.Format(time.RFC3339Nano))
}

// Only aggregate report DTOs go through this path. Waiters decode their own
// copy and may leave without cancelling another caller's database read.
func readKeyReport[T any](ctx context.Context, cache *keyReportCache, query string, load func(context.Context) (T, error)) (T, error) {
	var zero T
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	if cache == nil {
		return load(ctx)
	}
	key := fmt.Sprintf("%s%x", cache.prefix, sha256.Sum256([]byte(query)))
	result := cache.flight.DoChan(key, func() (any, error) {
		shared, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer cancel()
		if time.Now().UnixNano() >= cache.retry.Load() {
			op, stop := context.WithTimeout(shared, keyReportCacheIO)
			b, err := cache.redis.Get(op, key).Bytes()
			stop()
			if err == nil {
				var check T
				if json.Unmarshal(b, &check) == nil {
					return b, nil
				}
			} else if !errors.Is(err, redis.Nil) {
				cache.retry.Store(time.Now().Add(time.Second).UnixNano())
			}
		}
		value, err := load(shared)
		if err != nil {
			return nil, err
		}
		b, err := json.Marshal(value)
		if err != nil {
			return nil, err
		}
		if time.Now().UnixNano() >= cache.retry.Load() {
			op, stop := context.WithTimeout(shared, keyReportCacheIO)
			err = cache.redis.Set(op, key, b, cache.ttl).Err()
			stop()
			if err != nil {
				cache.retry.Store(time.Now().Add(time.Second).UnixNano())
			}
		}
		return b, nil
	})
	select {
	case <-ctx.Done():
		return zero, ctx.Err()
	case r := <-result:
		if r.Err != nil {
			return zero, r.Err
		}
		var value T
		err := json.Unmarshal(r.Val.([]byte), &value)
		return value, err
	}
}
