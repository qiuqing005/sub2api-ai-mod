package chatgptcookies

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"reflect"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/publicsuffix"
)

var ErrSnapshotConflict = errors.New("browser cookie snapshot conflict")

type CookieKey struct{ Domain, Path, Name string }

type SnapshotEntry struct {
	CanonicalHost string
	Domain        string
	Path          string
	Name          string
	Value         string
	HostOnly      bool
	Persistent    bool
	ExpiresAt     time.Time
	Secure        bool
	HttpOnly      bool
	SameSite      http.SameSite
	Quoted        bool
	Deleted       bool
	CreationAt    time.Time
	LastAccessAt  time.Time
	UpdatedAt     time.Time
	SeqNum        uint64
}

func (e SnapshotEntry) key() CookieKey { return CookieKey{e.Domain, e.Path, e.Name} }
func (e SnapshotEntry) cookie() *http.Cookie {
	domain := e.Domain
	if e.HostOnly {
		domain = ""
	}
	c := &http.Cookie{Name: e.Name, Value: e.Value, Domain: domain, Path: e.Path, Secure: e.Secure, HttpOnly: e.HttpOnly, SameSite: e.SameSite, Quoted: e.Quoted}
	if e.Persistent {
		c.Expires = e.ExpiresAt
	}
	if e.Deleted {
		c.MaxAge = -1
	}
	return c
}

type Snapshot struct {
	ScopeKey   string
	Epoch      string
	Revision   int64
	CapturedAt time.Time
	ValidUntil time.Time
	Entries    []SnapshotEntry
}

// SnapshotStore owns the epoch and monotonic revision. A lost/expired key must
// allocate a new epoch; callers may never relabel an old snapshot with it.
type SnapshotStore interface {
	Load(context.Context, string) (Snapshot, error)
	CAS(context.Context, Snapshot, Snapshot) (Snapshot, bool, error)
}

type Limits struct{ Entries, Bytes, CookieBytes int }

func DefaultLimits() Limits { return Limits{32, 32768, 8192} }

type managedJar struct {
	mu       sync.Mutex
	snapshot Snapshot
	base     map[CookieKey]SnapshotEntry
	entries  map[CookieKey]SnapshotEntry
	limits   Limits
	nextSeq  uint64
	dirty    bool
}

func NewManagedJar(snapshot Snapshot, limits Limits) (*Jar, error) {
	if limits.Entries <= 0 || limits.Bytes <= 0 || limits.CookieBytes <= 0 {
		return nil, fmt.Errorf("invalid cookie budgets")
	}
	j := NewJar()
	j.managed = &managedJar{limits: limits}
	if err := j.installSnapshotLocked(snapshot, time.Now()); err != nil {
		return nil, err
	}
	return j, nil
}

func normalizeEntry(u *url.URL, c *http.Cookie, now time.Time) (SnapshotEntry, bool) {
	if !IsChatGPTURL(u) || c == nil || !IsAllowedName(c.Name) || c.Valid() != nil {
		return SnapshotEntry{}, false
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	domain := strings.ToLower(strings.TrimPrefix(c.Domain, "."))
	if domain == "" {
		domain = host
	}
	path := c.Path
	if path == "" || path[0] != '/' {
		path = "/"
		if i := strings.LastIndex(u.Path, "/"); i > 0 {
			path = u.Path[:i]
		}
	}
	// Delegate domain, public-suffix and host-only acceptance to Go's Jar.
	probe, _ := cookiejar.New(&cookiejar.Options{PublicSuffixList: publicsuffix.List})
	check := *c
	check.Path, check.Expires, check.MaxAge = path, time.Time{}, 0
	probeURL := *u
	probeURL.Path = path
	probe.SetCookies(&probeURL, []*http.Cookie{&check})
	if len(probe.Cookies(&probeURL)) != 1 {
		return SnapshotEntry{}, false
	}
	e := SnapshotEntry{CanonicalHost: host, Domain: domain, Path: path, Name: c.Name, Value: c.Value, HostOnly: c.Domain == "", Secure: c.Secure, HttpOnly: c.HttpOnly, SameSite: c.SameSite, Quoted: c.Quoted, CreationAt: now, LastAccessAt: now, UpdatedAt: now}
	if c.MaxAge < 0 {
		e.Deleted = true
	}
	if c.MaxAge > 0 {
		e.Persistent = true
		// Avoid Duration multiplication overflow for server-supplied Max-Age.
		seconds := min(int64(c.MaxAge), int64((100*365*24*time.Hour)/time.Second))
		e.ExpiresAt = now.Add(time.Duration(seconds) * time.Second)
	} else if !c.Expires.IsZero() {
		e.Persistent = true
		e.ExpiresAt = c.Expires
	}
	if e.Persistent && !e.ExpiresAt.After(now) {
		e.Deleted = true
	}
	if e.Deleted {
		e.Value = ""
	}
	return e, true
}

func (j *Jar) setManagedCookies(u *url.URL, cookies []*http.Cookie) {
	m := j.managed
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	for _, c := range cookies {
		e, ok := normalizeEntry(u, c, now)
		if !ok || len(e.cookie().String()) > m.limits.CookieBytes {
			continue
		}
		key := e.key()
		old, exists := m.entries[key]
		if exists {
			e.CreationAt, e.SeqNum = old.CreationAt, old.SeqNum
		} else {
			m.nextSeq++
			e.SeqNum = m.nextSeq
		}
		if !exists && len(m.entries) >= m.limits.Entries {
			continue
		}
		bytes := entriesBytes(m.entries) - entryBytes(old) + entryBytes(e)
		if !exists {
			bytes = entriesBytes(m.entries) + entryBytes(e)
		}
		if bytes > m.limits.Bytes {
			continue
		}
		m.entries[key] = e
		m.dirty = true
		j.inner.SetCookies(u, []*http.Cookie{e.cookie()})
	}
}

func (j *Jar) managedCookies(u *url.URL) []*http.Cookie {
	if !IsChatGPTURL(u) {
		return nil
	}
	m := j.managed
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	for key, e := range m.entries {
		if !e.Deleted && e.Persistent && !e.ExpiresAt.After(now) {
			e.Deleted = true
			e.Value = ""
			e.UpdatedAt = now
			m.entries[key] = e
			m.dirty = true
		}
	}
	return j.inner.Cookies(u)
}

func entryBytes(e SnapshotEntry) int {
	return len(e.CanonicalHost) + len(e.Domain) + len(e.Path) + len(e.Name) + len(e.Value) + 128
}
func entriesBytes(entries map[CookieKey]SnapshotEntry) int {
	total := 0
	for _, e := range entries {
		total += entryBytes(e)
	}
	return total
}

func snapshotEntries(entries map[CookieKey]SnapshotEntry) []SnapshotEntry {
	result := make([]SnapshotEntry, 0, len(entries))
	for _, e := range entries {
		result = append(result, e)
	}
	sort.Slice(result, func(i, k int) bool {
		if !result[i].CreationAt.Equal(result[k].CreationAt) {
			return result[i].CreationAt.Before(result[k].CreationAt)
		}
		if result[i].SeqNum != result[k].SeqNum {
			return result[i].SeqNum < result[k].SeqNum
		}
		return fmt.Sprint(result[i].key()) < fmt.Sprint(result[k].key())
	})
	return result
}

func (j *Jar) ExportSnapshot(now time.Time) Snapshot {
	if j == nil || j.managed == nil {
		return Snapshot{}
	}
	m := j.managed
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.snapshot
	s.CapturedAt = now
	s.Entries = snapshotEntries(m.entries)
	return s
}

func (j *Jar) ImportSnapshot(s Snapshot, now time.Time) error {
	if j == nil || j.managed == nil {
		return fmt.Errorf("unmanaged cookie jar")
	}
	m := j.managed
	m.mu.Lock()
	defer m.mu.Unlock()
	if s.ScopeKey != m.snapshot.ScopeKey || s.Epoch != m.snapshot.Epoch || s.Revision < m.snapshot.Revision || !s.ValidUntil.After(now) {
		return ErrSnapshotConflict
	}
	if s.Revision == m.snapshot.Revision {
		return nil
	}
	if m.dirty {
		return ErrSnapshotConflict
	}
	return j.installSnapshotLocked(s, now)
}

func (j *Jar) installSnapshotLocked(s Snapshot, now time.Time) error {
	m := j.managed
	if s.ScopeKey == "" || s.Epoch == "" || s.Revision < 1 || !s.ValidUntil.After(now) || len(s.Entries) > m.limits.Entries {
		return ErrSnapshotConflict
	}
	entries := make(map[CookieKey]SnapshotEntry, len(s.Entries))
	for _, e := range s.Entries {
		u := &url.URL{Scheme: "https", Host: e.CanonicalHost, Path: e.Path}
		normalized, ok := normalizeEntry(u, e.cookie(), now)
		if !ok || normalized.key() != e.key() || normalized.HostOnly != e.HostOnly || len(e.cookie().String()) > m.limits.CookieBytes {
			return fmt.Errorf("invalid cookie snapshot entry")
		}
		if _, duplicate := entries[e.key()]; duplicate {
			return fmt.Errorf("duplicate cookie snapshot key")
		}
		entries[e.key()] = e
	}
	if entriesBytes(entries) > m.limits.Bytes {
		return fmt.Errorf("cookie snapshot exceeds budget")
	}
	inner, _ := cookiejar.New(&cookiejar.Options{PublicSuffixList: publicsuffix.List})
	for _, e := range snapshotEntries(entries) {
		inner.SetCookies(&url.URL{Scheme: "https", Host: e.CanonicalHost, Path: e.Path}, []*http.Cookie{e.cookie()})
		if e.SeqNum > m.nextSeq {
			m.nextSeq = e.SeqNum
		}
	}
	m.entries = entries
	m.base = cloneEntries(entries)
	m.snapshot = s
	m.snapshot.Entries = nil
	m.dirty = false
	j.inner = inner
	return nil
}

func cloneEntries(in map[CookieKey]SnapshotEntry) map[CookieKey]SnapshotEntry {
	out := make(map[CookieKey]SnapshotEntry, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// Synchronize applies only this jar's changed keys on CAS conflict. Remote
// changes to the same key win; no stale full snapshot can resurrect a deletion.
func (j *Jar) Synchronize(ctx context.Context, store SnapshotStore) error {
	if j == nil || j.managed == nil {
		return nil
	}
	m := j.managed
	m.mu.Lock()
	defer m.mu.Unlock()
	for attempt := 0; attempt < 4; attempt++ {
		remote, err := store.Load(ctx, m.snapshot.ScopeKey)
		if err != nil {
			return err
		}
		if remote.Epoch != m.snapshot.Epoch {
			if err := j.installSnapshotLocked(remote, time.Now()); err != nil {
				return err
			}
			return ErrSnapshotConflict
		}
		if !m.snapshot.ValidUntil.After(time.Now()) {
			if err := j.installSnapshotLocked(remote, time.Now()); err != nil {
				return err
			}
			return ErrSnapshotConflict
		}
		if !m.dirty {
			if remote.ValidUntil.After(time.Now().Add(10 * time.Minute)) {
				return j.installSnapshotLocked(remote, time.Now())
			}
			next := remote
			next.CapturedAt = time.Now()
			next.ValidUntil = next.CapturedAt.Add(30 * time.Minute)
			committed, ok, err := store.CAS(ctx, remote, next)
			if err != nil {
				return err
			}
			if !ok {
				continue
			}
			return j.installSnapshotLocked(committed, time.Now())
		}
		merged := make(map[CookieKey]SnapshotEntry, len(remote.Entries))
		for _, e := range remote.Entries {
			merged[e.key()] = e
		}
		for k, e := range m.entries {
			previous, was := m.base[k]
			if was && reflect.DeepEqual(previous, e) {
				continue
			}
			current, exists := merged[k]
			if was == exists && (!was || reflect.DeepEqual(previous, current)) {
				merged[k] = e
			}
		}
		now := time.Now()
		for k, e := range merged {
			if e.Deleted && now.Sub(e.UpdatedAt) > 30*time.Minute {
				delete(merged, k)
			}
		}
		if len(merged) > m.limits.Entries || entriesBytes(merged) > m.limits.Bytes {
			return fmt.Errorf("merged cookie snapshot exceeds budget")
		}
		next := remote
		next.Entries = snapshotEntries(merged)
		next.CapturedAt = now
		next.ValidUntil = now.Add(30 * time.Minute)
		committed, ok, err := store.CAS(ctx, remote, next)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		return j.installSnapshotLocked(committed, now)
	}
	return ErrSnapshotConflict
}

func (j *Jar) PayloadBytes() int {
	if j == nil || j.managed == nil {
		return 0
	}
	m := j.managed
	m.mu.Lock()
	defer m.mu.Unlock()
	return entriesBytes(m.entries)
}
