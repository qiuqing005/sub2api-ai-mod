package service

import (
	"context"
	"fmt"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	gocache "github.com/patrickmn/go-cache"
	"golang.org/x/sync/singleflight"
)

type userGroupRateResolver struct {
	repo         UserGroupRateRepository
	cache        *gocache.Cache
	cacheTTL     time.Duration
	sf           *singleflight.Group
	logComponent string
}

type userGroupRateResolution struct {
	multiplier  float64
	hasOverride bool
}

func newUserGroupRateResolver(repo UserGroupRateRepository, cache *gocache.Cache, cacheTTL time.Duration, sf *singleflight.Group, logComponent string) *userGroupRateResolver {
	if cacheTTL <= 0 {
		cacheTTL = defaultUserGroupRateCacheTTL
	}
	if cache == nil {
		cache = gocache.New(cacheTTL, time.Minute)
	}
	if logComponent == "" {
		logComponent = "service.gateway"
	}
	if sf == nil {
		sf = &singleflight.Group{}
	}

	return &userGroupRateResolver{
		repo:         repo,
		cache:        cache,
		cacheTTL:     cacheTTL,
		sf:           sf,
		logComponent: logComponent,
	}
}

func (r *userGroupRateResolver) Resolve(ctx context.Context, userID, groupID int64, groupDefaultMultiplier float64) float64 {
	multiplier, _ := r.ResolveWithSource(ctx, userID, groupID, groupDefaultMultiplier)
	return multiplier
}

func (r *userGroupRateResolver) ResolveWithSource(ctx context.Context, userID, groupID int64, groupDefaultMultiplier float64) (float64, bool) {
	if r == nil || userID <= 0 || groupID <= 0 {
		return groupDefaultMultiplier, false
	}

	key := fmt.Sprintf("%d:%d", userID, groupID)
	if r.cache != nil {
		if cached, ok := r.cache.Get(key); ok {
			if resolution, castOK := cached.(userGroupRateResolution); castOK {
				userGroupRateCacheHitTotal.Add(1)
				return resolution.multiplier, resolution.hasOverride
			}
			if multiplier, castOK := cached.(float64); castOK {
				userGroupRateCacheHitTotal.Add(1)
				// Compatibility for values cached by an older process. An exact
				// match cannot prove whether an explicit user override existed.
				return multiplier, multiplier != groupDefaultMultiplier
			}
		}
	}
	if r.repo == nil {
		return groupDefaultMultiplier, false
	}
	userGroupRateCacheMissTotal.Add(1)

	value, err, shared := r.sf.Do(key, func() (any, error) {
		if r.cache != nil {
			if cached, ok := r.cache.Get(key); ok {
				if resolution, castOK := cached.(userGroupRateResolution); castOK {
					userGroupRateCacheHitTotal.Add(1)
					return resolution, nil
				}
				if multiplier, castOK := cached.(float64); castOK {
					userGroupRateCacheHitTotal.Add(1)
					return userGroupRateResolution{
						multiplier:  multiplier,
						hasOverride: multiplier != groupDefaultMultiplier,
					}, nil
				}
			}
		}

		userGroupRateCacheLoadTotal.Add(1)
		userRate, repoErr := r.repo.GetByUserAndGroup(ctx, userID, groupID)
		if repoErr != nil {
			return nil, repoErr
		}

		resolution := userGroupRateResolution{multiplier: groupDefaultMultiplier}
		if userRate != nil {
			resolution.multiplier = *userRate
			resolution.hasOverride = true
		}
		if r.cache != nil {
			r.cache.Set(key, resolution, r.cacheTTL)
		}
		return resolution, nil
	})
	if shared {
		userGroupRateCacheSFSharedTotal.Add(1)
	}
	if err != nil {
		userGroupRateCacheFallbackTotal.Add(1)
		logger.LegacyPrintf(r.logComponent, "get user group rate failed, fallback to group default: user=%d group=%d err=%v", userID, groupID, err)
		return groupDefaultMultiplier, false
	}

	resolution, ok := value.(userGroupRateResolution)
	if !ok {
		userGroupRateCacheFallbackTotal.Add(1)
		return groupDefaultMultiplier, false
	}
	return resolution.multiplier, resolution.hasOverride
}
