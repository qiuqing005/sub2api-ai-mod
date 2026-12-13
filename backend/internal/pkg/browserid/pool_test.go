package browserid

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/chatgptcookies"
	"github.com/stretchr/testify/require"
)

type poolSnapshots struct {
	mu        sync.Mutex
	snapshots map[string]chatgptcookies.Snapshot
}

func (s *poolSnapshots) Load(_ context.Context, key string) (chatgptcookies.Snapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.snapshots == nil {
		s.snapshots = map[string]chatgptcookies.Snapshot{}
	}
	snap, ok := s.snapshots[key]
	if !ok {
		snap = chatgptcookies.Snapshot{ScopeKey: key, Epoch: "epoch-" + key, Revision: 1, ValidUntil: time.Now().Add(time.Hour)}
		s.snapshots[key] = snap
	}
	return snap, nil
}
func (s *poolSnapshots) CAS(_ context.Context, old, next chatgptcookies.Snapshot) (chatgptcookies.Snapshot, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	current := s.snapshots[old.ScopeKey]
	if current.Epoch != old.Epoch || current.Revision != old.Revision {
		return current, false, nil
	}
	next.Revision = old.Revision + 1
	s.snapshots[old.ScopeKey] = next
	return next, true, nil
}
func poolIdentity(id, gen int64) Identity {
	return Identity{AccountID: id, Generation: gen, SubjectHash: fmt.Sprint(id), Seed: fmt.Sprint(id), TemplateID: "ff120-macos", Revision: 1, Language: "en-US"}
}

func TestPoolBoundedDrainAndCancellation(t *testing.T) {
	limits := DefaultPoolLimits()
	limits.Clients = 1
	limits.Overflow = 1
	limits.Wait = 30 * time.Millisecond
	p, err := NewPool(limits, &poolSnapshots{}, nil)
	require.NoError(t, err)
	first, err := p.Acquire(context.Background(), poolIdentity(1, 1), Options{})
	require.NoError(t, err)
	p.RetireAccount(1, 2)
	second, err := p.Acquire(context.Background(), poolIdentity(1, 2), Options{})
	require.NoError(t, err)
	p.RetireAccount(1, 3)
	_, err = p.Acquire(context.Background(), poolIdentity(1, 3), Options{})
	require.ErrorIs(t, err, ErrPoolExhausted)
	require.Equal(t, 2, p.Stats().Draining)
	require.Equal(t, 2, p.Stats().Leases)
	first.Release()
	first.Release()
	third, err := p.Acquire(context.Background(), poolIdentity(1, 3), Options{})
	require.NoError(t, err)
	_, err = p.Acquire(context.Background(), poolIdentity(1, 1), Options{})
	require.ErrorIs(t, err, ErrRetiredIdentity)
	second.Release()
	third.Release()
	require.Zero(t, p.Stats().Leases)
	require.Zero(t, p.Stats().Draining)
}

func TestPoolCookieIsolationAcrossAccountsAndClientOptions(t *testing.T) {
	store := &poolSnapshots{}
	limits := DefaultPoolLimits()
	limits.Wait = time.Second
	p, err := NewPool(limits, store, nil)
	require.NoError(t, err)
	root, _ := url.Parse("https://chatgpt.com/")
	var wg sync.WaitGroup
	errors := make(chan error, 100)
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			account := int64(i%2 + 1)
			lease, err := p.Acquire(context.Background(), poolIdentity(account, 1), Options{ChatGPTCookies: true, Timeout: time.Duration(i%3+1) * time.Second})
			if err != nil {
				errors <- err
				return
			}
			defer lease.Release()
			for _, cookie := range lease.CookieJar.Cookies(root) {
				if cookie.Value != fmt.Sprint(account) {
					errors <- fmt.Errorf("cross-account cookie: %v", cookie)
					return
				}
			}
			lease.CookieJar.SetCookies(root, []*http.Cookie{{Name: "__cf_bm", Value: fmt.Sprint(account), Path: "/"}})
			if err := lease.CookieJar.Synchronize(context.Background(), store); err != nil {
				errors <- err
			}
		}(i)
	}
	wg.Wait()
	close(errors)
	for err := range errors {
		require.NoError(t, err)
	}
	require.Equal(t, 2, p.Stats().Jars)
	require.Zero(t, p.Stats().Leases)
	for id := int64(1); id <= 2; id++ {
		snapshot, err := store.Load(context.Background(), poolIdentity(id, 1).Scope())
		require.NoError(t, err)
		require.Len(t, snapshot.Entries, 1)
		require.Equal(t, fmt.Sprint(id), snapshot.Entries[0].Value)
	}
	lease, err := p.Acquire(context.Background(), poolIdentity(1, 1), Options{ChatGPTCookies: true})
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = p.Acquire(ctx, poolIdentity(1, 1), Options{ChatGPTCookies: true})
	require.ErrorIs(t, err, context.Canceled)
	lease.Release()
	require.Zero(t, p.Stats().Leases)
}

func TestRetirePreservesInFlightCookieUntilRelease(t *testing.T) {
	p, err := NewPool(DefaultPoolLimits(), &poolSnapshots{}, nil)
	require.NoError(t, err)
	old, err := p.Acquire(context.Background(), poolIdentity(1, 1), Options{ChatGPTCookies: true})
	require.NoError(t, err)
	root, _ := url.Parse("https://chatgpt.com/")
	old.CookieJar.SetCookies(root, []*http.Cookie{{Name: "cf_clearance", Value: "old"}})
	p.RetireAccount(1, 2)
	newLease, err := p.Acquire(context.Background(), poolIdentity(1, 2), Options{ChatGPTCookies: true})
	require.NoError(t, err)
	require.Len(t, old.CookieJar.Cookies(root), 1)
	require.Empty(t, newLease.CookieJar.Cookies(root))
	require.Equal(t, 2, p.Stats().Jars)
	old.Release()
	require.Equal(t, 1, p.Stats().Jars)
	newLease.Release()
}
