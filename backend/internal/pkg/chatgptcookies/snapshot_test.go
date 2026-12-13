package chatgptcookies

import (
	"context"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/net/publicsuffix"
)

type memorySnapshots struct {
	mu       sync.Mutex
	snapshot Snapshot
}

func (s *memorySnapshots) Load(context.Context, string) (Snapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.snapshot, nil
}
func (s *memorySnapshots) CAS(_ context.Context, old, next Snapshot) (Snapshot, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if old.Epoch != s.snapshot.Epoch || old.Revision != s.snapshot.Revision {
		return s.snapshot, false, nil
	}
	next.Revision = old.Revision + 1
	s.snapshot = next
	return next, true, nil
}
func cookieTestSnapshot() Snapshot {
	return Snapshot{ScopeKey: "acct:1|gen:1", Epoch: "epoch-1", Revision: 1, CapturedAt: time.Now(), ValidUntil: time.Now().Add(time.Hour)}
}

func TestManagedCookieSnapshotDifferential(t *testing.T) {
	jar, err := NewManagedJar(cookieTestSnapshot(), DefaultLimits())
	require.NoError(t, err)
	standard, _ := cookiejar.New(&cookiejar.Options{PublicSuffixList: publicsuffix.List})
	root, _ := url.Parse("https://chatgpt.com/a/b")
	sub, _ := url.Parse("https://a.chatgpt.com/a/b")
	for _, tc := range []struct {
		u *url.URL
		c *http.Cookie
	}{
		{root, &http.Cookie{Name: "cf_clearance", Value: "host", Path: "/"}},
		{root, &http.Cookie{Name: "cf_clearance", Value: "domain", Domain: ".chatgpt.com", Path: "/"}},
		{sub, &http.Cookie{Name: "cf_clearance", Value: "sub-overwrite", Domain: "chatgpt.com", Path: "/"}},
		{root, &http.Cookie{Name: "__cf_bm", Value: "path", MaxAge: 3600}},
		{root, &http.Cookie{Name: "__cf_bm", Value: "root", Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode}},
		{sub, &http.Cookie{Name: "cf_clearance", Domain: ".chatgpt.com", Path: "/", MaxAge: -1}},
	} {
		jar.SetCookies(tc.u, []*http.Cookie{tc.c})
		standard.SetCookies(tc.u, []*http.Cookie{tc.c})
		require.Equal(t, standard.Cookies(root), jar.Cookies(root))
		require.Equal(t, standard.Cookies(sub), jar.Cookies(sub))
		snapshot := jar.ExportSnapshot(time.Now())
		require.NotEmpty(t, snapshot.Entries)
		restored, err := NewManagedJar(snapshot, DefaultLimits())
		require.NoError(t, err)
		require.Equal(t, jar.Cookies(root), restored.Cookies(root))
		require.Equal(t, jar.Cookies(sub), restored.Cookies(sub))
	}
}

func TestManagedCookieCASDeletionCannotResurrect(t *testing.T) {
	ctx := context.Background()
	store := &memorySnapshots{snapshot: cookieTestSnapshot()}
	a, err := NewManagedJar(store.snapshot, DefaultLimits())
	require.NoError(t, err)
	u, _ := url.Parse("https://chatgpt.com/")
	a.SetCookies(u, []*http.Cookie{{Name: "cf_clearance", Value: "initial"}})
	require.NoError(t, a.Synchronize(ctx, store))
	stale := a.ExportSnapshot(time.Now())
	b, err := NewManagedJar(stale, DefaultLimits())
	require.NoError(t, err)
	a.SetCookies(u, []*http.Cookie{{Name: "cf_clearance", MaxAge: -1}})
	require.NoError(t, a.Synchronize(ctx, store))
	b.SetCookies(u, []*http.Cookie{{Name: "cf_clearance", Value: "stale-response"}, {Name: "__oailb", Value: "independent"}})
	require.NoError(t, b.Synchronize(ctx, store))
	got := b.Cookies(u)
	require.Len(t, got, 1)
	require.Equal(t, "__oailb", got[0].Name)
	require.ErrorIs(t, b.ImportSnapshot(stale, time.Now()), ErrSnapshotConflict)
	store.snapshot.Epoch = "epoch-2"
	store.snapshot.Revision = 1
	store.snapshot.Entries = nil
	require.ErrorIs(t, b.Synchronize(ctx, store), ErrSnapshotConflict)
	require.Empty(t, b.Cookies(u))
}

func TestManagedCookieBudgetsAndExpiry(t *testing.T) {
	for _, size := range []int{2048, 4096, 8000} {
		jar, err := NewManagedJar(cookieTestSnapshot(), DefaultLimits())
		require.NoError(t, err)
		u, _ := url.Parse("https://chatgpt.com/")
		jar.SetCookies(u, []*http.Cookie{{Name: "cf_clearance", Value: strings.Repeat("x", size), MaxAge: 60}})
		require.Len(t, jar.Cookies(u), 1)
		s := jar.ExportSnapshot(time.Now())
		originalExpiry := s.Entries[0].ExpiresAt
		restored, err := NewManagedJar(s, DefaultLimits())
		require.NoError(t, err)
		require.Equal(t, originalExpiry, restored.ExportSnapshot(time.Now()).Entries[0].ExpiresAt)
		jar.SetCookies(u, []*http.Cookie{{Name: "cf_clearance", Value: strings.Repeat("y", 8193)}})
		require.Equal(t, strings.Repeat("x", size), jar.Cookies(u)[0].Value)
		s.ValidUntil = time.Now().Add(-time.Second)
		require.Error(t, restored.ImportSnapshot(s, time.Now()))
	}
}

func TestManagedCookieRenewalDoesNotExtendCookieExpiry(t *testing.T) {
	snapshot := cookieTestSnapshot()
	snapshot.ValidUntil = time.Now().Add(time.Minute)
	jar, err := NewManagedJar(snapshot, DefaultLimits())
	require.NoError(t, err)
	u, _ := url.Parse("https://chatgpt.com/")
	jar.SetCookies(u, []*http.Cookie{{Name: "cf_clearance", Value: "fixed", MaxAge: 3600}})
	store := &memorySnapshots{snapshot: snapshot}
	require.NoError(t, jar.Synchronize(context.Background(), store))
	expires := jar.ExportSnapshot(time.Now()).Entries[0].ExpiresAt
	store.snapshot.ValidUntil = time.Now().Add(time.Minute)
	store.snapshot.Revision++
	require.NoError(t, jar.Synchronize(context.Background(), store))
	require.True(t, store.snapshot.ValidUntil.After(time.Now().Add(20*time.Minute)))
	require.Equal(t, expires, jar.ExportSnapshot(time.Now()).Entries[0].ExpiresAt)
}

func TestManagedCookieExpiredBaselineCannotResurrectCollectedTombstone(t *testing.T) {
	snapshot := cookieTestSnapshot()
	jar, err := NewManagedJar(snapshot, DefaultLimits())
	require.NoError(t, err)
	u, _ := url.Parse("https://chatgpt.com/")
	jar.SetCookies(u, []*http.Cookie{{Name: "__cf_bm", Value: "stale"}})
	jar.managed.snapshot.ValidUntil = time.Now().Add(-time.Second)
	remote := snapshot
	remote.Revision = 10
	remote.Entries = nil
	require.ErrorIs(t, jar.Synchronize(context.Background(), &memorySnapshots{snapshot: remote}), ErrSnapshotConflict)
	require.Empty(t, jar.Cookies(u))
}
