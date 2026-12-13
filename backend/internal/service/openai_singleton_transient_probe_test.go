//go:build unit

package service

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestSingletonTransientProbeSelection(t *testing.T) {
	const model = "gpt-5.1"
	gid := int64(38100)
	ctx := context.Background()
	for _, mode := range []string{"legacy", "load", "advanced"} {
		for _, test := range []string{"single", "healthy peer", "two cooling", "previous", "previous healthy peer", "foreign previous", "excluded", "429", "disabled", "no balance", "unsupported model", "no compact", "compact", "full", "mixed"} {
			t.Run(mode+"/"+test, func(t *testing.T) {
				resetOpenAIAdvancedSchedulerSettingCacheForTest()
				pool := newLegacySchedulerDecisionTestAccounts(gid, true)
				switch test {
				case "healthy peer", "two cooling", "previous healthy peer":
				case "mixed":
					pool[1].Platform = PlatformGemini
				default:
					pool = pool[:1]
				}
				a := &pool[0]
				capacity := schedulerTestConcurrencyCache{}
				excluded := map[int64]struct{}{}
				var response string
				compact := false
				switch test {
				case "excluded":
					excluded[a.ID] = struct{}{}
				case "429":
					until := time.Now().Add(time.Minute)
					a.RateLimitResetAt = &until
				case "disabled":
					a.Status = StatusError
				case "no balance":
					a.Extra["quota_limit"], a.Extra["quota_used"] = 10.0, 10.0
				case "unsupported model":
					a.Credentials = map[string]any{"model_mapping": map[string]any{"different-model": "different-model"}}
				case "no compact", "compact":
					compact = true
					a.Extra["openai_compact_supported"] = test == "compact"
				case "full":
					capacity.acquireResults = map[int64]bool{a.ID: false}
				case "previous", "previous healthy peer", "foreign previous":
					response = "resp_probe"
				}
				s := newLegacySchedulerDecisionTestService(pool, mode != "legacy", capacity)
				if mode == "advanced" {
					s.rateLimitService = newOpenAIAdvancedSchedulerRateLimitService("true")
				}
				if response != "" {
					owner := a.ID
					if test == "foreign previous" {
						owner++
					}
					require.NoError(t, s.getOpenAIWSStateStore().BindResponseAccount(ctx, gid, response, owner, time.Hour))
				}
				cool := func(acc *Account) {
					for range 2 {
						s.recordOpenAIAccountModelTransientFailure(acc, model, time.Now())
					}
				}
				cool(a)
				if test == "two cooling" {
					cool(&pool[1])
				}
				pick := func() (*AccountSelectionResult, OpenAIAccountScheduleDecision, error) {
					return s.SelectAccountWithScheduler(ctx, &gid, response, "", model, excluded, OpenAIUpstreamTransportAny, compact)
				}
				result, decision, err := pick()
				defer releaseLegacySchedulerDecisionSelection(result)
				switch test {
				case "single", "compact", "previous", "previous healthy peer", "mixed":
					require.NoError(t, err)
					require.True(t, result.Acquired)
					require.Equal(t, a.ID, result.Account.ID)
					if response != "" {
						require.True(t, decision.StickyPreviousHit)
					}
					retry, _, err := pick()
					require.Error(t, err, "do not reuse the permit")
					require.Nil(t, retry)
					if response != "" {
						id, err := s.getOpenAIWSStateStore().GetResponseAccount(ctx, gid, response)
						require.NoError(t, err)
						require.Equal(t, a.ID, id)
					}
				case "healthy peer":
					require.NoError(t, err)
					require.Equal(t, pool[1].ID, result.Account.ID)
				default:
					require.Error(t, err)
					require.Nil(t, result)
				}
			})
		}
	}
}

func TestSingletonTransientProbeFullSelectionConcurrent(t *testing.T) {
	resetOpenAIAdvancedSchedulerSettingCacheForTest()
	const model = "gpt-5.1"
	gid := int64(38100)
	pool := newLegacySchedulerDecisionTestAccounts(gid, true)[:1]
	s := newLegacySchedulerDecisionTestService(pool, true, schedulerTestConcurrencyCache{})
	s.rateLimitService = newOpenAIAdvancedSchedulerRateLimitService("true")
	for range 2 {
		s.recordOpenAIAccountModelTransientFailure(&pool[0], model, time.Now())
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	var granted, other atomic.Int32
	for range 200 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			r, _, err := s.SelectAccountWithScheduler(context.Background(), &gid, "", "", model, nil, OpenAIUpstreamTransportAny, false)
			if err == nil && r != nil && r.Acquired && r.Account.ID == pool[0].ID {
				granted.Add(1)
			} else if err == nil || r != nil {
				other.Add(1)
			}
			releaseLegacySchedulerDecisionSelection(r)
		}()
	}
	close(start)
	wg.Wait()
	require.EqualValues(t, 1, granted.Load())
	require.Zero(t, other.Load())
	s.ReportOpenAIAccountScheduleResult(&pool[0], model, true, nil)
	r, _, err := s.SelectAccountWithScheduler(context.Background(), &gid, "", "", model, nil, OpenAIUpstreamTransportAny, false)
	require.NoError(t, err)
	require.True(t, r.Acquired)
	releaseLegacySchedulerDecisionSelection(r)
}

func TestSingletonTransientProbeConcurrent(t *testing.T) {
	state := newOpenAIAccountModelTransientState(8)
	key := openAIAccountModelKey{AccountID: 8, Model: "test"}
	now := time.Now()
	state.recordFailure(key.AccountID, key.Model, now)
	first := state.recordFailure(key.AccountID, key.Model, now)
	var accepted atomic.Int32
	start := make(chan struct{})
	var wg sync.WaitGroup
	for range 200 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if state.claimProbe(key, first.BlockUntil) {
				accepted.Add(1)
			}
		}()
	}
	close(start)
	wg.Wait()
	require.EqualValues(t, 1, accepted.Load())
	newer := state.recordFailure(key.AccountID, key.Model, now.Add(time.Second))
	require.False(t, state.claimProbe(key, first.BlockUntil))
	require.False(t, state.claimProbe(key, newer.BlockUntil))
	state.recordSuccess(key.AccountID, key.Model)
	for i := range 2 {
		d := state.recordFailure(key.AccountID, key.Model, now.Add(time.Duration(i+2)*time.Second))
		if i == 1 {
			require.True(t, state.claimProbe(key, d.BlockUntil))
		}
	}
}
