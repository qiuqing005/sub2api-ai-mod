package browserid

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/imroc/req/v3"
	"github.com/stretchr/testify/require"
)

func TestPoolInitializationFailureAndCancelledReuse(t *testing.T) {
	limits := DefaultPoolLimits()
	limits.Clients, limits.Overflow = 1, 0
	failed := true
	p, err := NewPool(limits, &poolSnapshots{}, func(id Identity, opts Options, jar http.CookieJar) (*req.Client, error) {
		if failed {
			return nil, errors.New("injected initialization failure")
		}
		return NewClient(id, opts, jar)
	})
	require.NoError(t, err)
	_, err = p.Acquire(context.Background(), poolIdentity(1, 1), Options{ChatGPTCookies: true})
	require.Error(t, err)
	require.Zero(t, p.Stats().Initializing)
	require.Zero(t, p.Stats().Jars)
	failed = false
	l, err := p.Acquire(context.Background(), poolIdentity(1, 1), Options{})
	require.NoError(t, err)
	l.Release()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = p.Acquire(ctx, poolIdentity(1, 1), Options{})
	require.ErrorIs(t, err, context.Canceled)
	require.Zero(t, p.Stats().Leases)
}

func TestSlowInitializationDoesNotBlockOtherIdentities(t *testing.T) {
	started, proceed := make(chan struct{}), make(chan struct{})
	p, err := NewPool(DefaultPoolLimits(), &poolSnapshots{}, func(id Identity, opts Options, jar http.CookieJar) (*req.Client, error) {
		if id.AccountID == 1 {
			close(started)
			<-proceed
		}
		return NewClient(id, opts, jar)
	})
	require.NoError(t, err)
	done := make(chan error, 1)
	go func() {
		l, err := p.Acquire(context.Background(), poolIdentity(1, 1), Options{})
		if l != nil {
			l.Release()
		}
		done <- err
	}()
	<-started
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	l, err := p.Acquire(ctx, poolIdentity(2, 1), Options{})
	close(proceed)
	require.NoError(t, err)
	l.Release()
	require.NoError(t, <-done)
	require.Zero(t, p.Stats().Initializing)
}

func TestPoolBudgetMemoryAfterDrain(t *testing.T) {
	p, err := NewPool(DefaultPoolLimits(), &poolSnapshots{}, nil)
	require.NoError(t, err)
	var before, full, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	rssBefore := browserPoolTestRSS(t)
	cookieURL, err := url.Parse("https://chatgpt.com/backend-api/accounts/check")
	require.NoError(t, err)
	leases := make([]*Lease, 0, 576)
	for i := int64(1); i <= 576; i++ {
		l, err := p.Acquire(context.Background(), poolIdentity(i, 1), Options{ChatGPTCookies: true})
		require.NoError(t, err)
		for _, name := range []string{"__cf_bm", "cf_clearance", "__oailb"} {
			l.CookieJar.SetCookies(cookieURL, []*http.Cookie{{Name: name, Value: strings.Repeat("a", 7900), Path: "/", Secure: true, HttpOnly: true}})
		}
		require.Len(t, l.CookieJar.Cookies(cookieURL), 3)
		leases = append(leases, l)
	}
	runtime.ReadMemStats(&full)
	rssFull := browserPoolTestRSS(t)
	stats := p.Stats()
	require.Equal(t, 512, stats.Active)
	require.Equal(t, 64, stats.Overflow)
	require.Greater(t, stats.CookieBytes, 576*3*7900)
	require.LessOrEqual(t, stats.CookieBytes, 576*DefaultPoolLimits().Cookie.Bytes)
	for i, l := range leases {
		p.RetireAccount(int64(i+1), 2)
		l.Release()
	}
	leases = nil
	debug.FreeOSMemory()
	runtime.ReadMemStats(&after)
	require.Zero(t, p.Stats().Leases)
	require.Zero(t, p.Stats().Jars)
	require.Zero(t, p.Stats().Active)
	t.Logf("heap bytes baseline=%d full=%d drained=%d; cookie payload=%d", before.HeapAlloc, full.HeapAlloc, after.HeapAlloc, stats.CookieBytes)
	t.Logf("process RSS bytes baseline=%d full=%d drained=%d (Linux only; no live sockets)", rssBefore, rssFull, browserPoolTestRSS(t))
}

func browserPoolTestRSS(t *testing.T) uint64 {
	t.Helper()
	if runtime.GOOS != "linux" {
		return 0
	}
	data, err := os.ReadFile("/proc/self/statm")
	require.NoError(t, err)
	fields := strings.Fields(string(data))
	require.GreaterOrEqual(t, len(fields), 2)
	pages, err := strconv.ParseUint(fields[1], 10, 64)
	require.NoError(t, err)
	return pages * uint64(os.Getpagesize())
}
