package browserid

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/chatgptcookies"
	"github.com/Wei-Shaw/sub2api/internal/pkg/proxyurl"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/imroc/req/v3"
)

var ErrPoolExhausted = errors.New("browser auxiliary client pool exhausted")
var ErrRetiredIdentity = errors.New("browser identity has retired")

type PoolLimits struct {
	Clients  int
	Overflow int
	Jars     int
	Cookie   chatgptcookies.Limits
	Wait     time.Duration
	Idle     time.Duration
}

func DefaultPoolLimits() PoolLimits {
	return PoolLimits{512, 64, 2048, chatgptcookies.DefaultLimits(), 2 * time.Second, 30 * time.Minute}
}

type Options struct {
	NativeAPI      bool
	HeaderTimeout  time.Duration
	TLSProfile     *tlsfingerprint.Profile
	Proxy          string
	Timeout        time.Duration
	ChatGPTCookies bool
}
type ClientFactory func(Identity, Options, http.CookieJar) (*req.Client, error)

func NewClient(id Identity, opts Options, jar http.CookieJar) (*req.Client, error) {
	proxy, _, err := proxyurl.Parse(opts.Proxy)
	if err != nil {
		return nil, err
	}
	client := req.C().SetTimeout(opts.Timeout)
	if err := configure(client, id, jar, opts.NativeAPI); err != nil {
		return nil, err
	}
	if opts.TLSProfile != nil {
		if err := tlsfingerprint.ConfigureReq(client, opts.TLSProfile); err != nil {
			return nil, err
		}
	}
	if opts.NativeAPI {
		client.Headers = make(http.Header)
		client.SetTimeout(0)
	}
	if opts.NativeAPI || opts.HeaderTimeout > 0 {
		client.GetTransport().SetResponseHeaderTimeout(opts.HeaderTimeout)
	}
	if proxy != "" {
		client.SetProxyURL(proxy)
	}
	return client, nil
}

type Lease struct {
	Identity  Identity
	Client    *req.Client
	CookieJar *chatgptcookies.Jar
	once      sync.Once
	release   func()
	gate      chan struct{}
}

func (l *Lease) Release() {
	if l != nil {
		l.once.Do(func() {
			if l.release != nil {
				l.release()
			}
		})
	}
}

type clientEntry struct {
	id                 Identity
	client             *req.Client
	jar                *jarEntry
	refs               int
	overflow, draining bool
	used               time.Time
}
type jarEntry struct {
	jar                  *chatgptcookies.Jar
	attached, operations int
	draining             bool
	gate                 chan struct{}
}
type Stats struct {
	Active       int    `json:"active"`
	Overflow     int    `json:"overflow"`
	Draining     int    `json:"draining"`
	Initializing int    `json:"initializing"`
	Leases       int    `json:"leases"`
	Jars         int    `json:"jars"`
	DrainingJars int    `json:"draining_jars"`
	CookieBytes  int    `json:"cookie_bytes"`
	Exhausted    uint64 `json:"exhausted"`
	Fallbacks    uint64 `json:"fallbacks"`
}
type Pool struct {
	mu                   sync.Mutex
	clients              map[string]*clientEntry
	pending              map[string]bool
	pendingJars          map[string]bool
	jars                 map[string]*jarEntry
	retired              map[int64]int64
	notify               chan struct{}
	limits               PoolLimits
	store                chatgptcookies.SnapshotStore
	factory              ClientFactory
	exhausted, fallbacks uint64
}

func NewPool(limits PoolLimits, store chatgptcookies.SnapshotStore, factory ClientFactory) (*Pool, error) {
	if limits.Clients <= 0 || limits.Overflow < 0 || limits.Jars <= 0 || limits.Wait <= 0 || limits.Idle <= 0 || limits.Cookie.Entries <= 0 || limits.Cookie.Bytes <= 0 || limits.Cookie.CookieBytes <= 0 || int64(limits.Jars)*int64(limits.Cookie.Bytes) > 64<<20 {
		return nil, fmt.Errorf("invalid browser pool budgets")
	}
	if factory == nil {
		factory = NewClient
	}
	return &Pool{clients: make(map[string]*clientEntry), pending: make(map[string]bool), pendingJars: make(map[string]bool), jars: make(map[string]*jarEntry), retired: make(map[int64]int64), notify: make(chan struct{}), limits: limits, store: store, factory: factory}, nil
}

func (p *Pool) signalLocked() { close(p.notify); p.notify = make(chan struct{}) }

func (p *Pool) removeLocked(key string, e *clientEntry) {
	if e.refs != 0 {
		return
	}
	e.client.GetClient().CloseIdleConnections()
	delete(p.clients, key)
	if e.jar != nil {
		e.jar.attached--
		if e.jar.attached == 0 && e.jar.operations == 0 {
			delete(p.jars, e.id.Scope())
		}
	}
}

func (p *Pool) RetireAccount(accountID, minimumGeneration int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if minimumGeneration > p.retired[accountID] {
		p.retired[accountID] = minimumGeneration
	}
	for key, e := range p.clients {
		if e.id.AccountID == accountID && e.id.Generation < minimumGeneration {
			e.draining = true
			if e.jar != nil {
				e.jar.draining = true
			}
			p.removeLocked(key, e)
		}
	}
	p.signalLocked()
}

func (p *Pool) Acquire(ctx context.Context, id Identity, opts Options) (*Lease, error) {
	resolved, _, err := id.Resolve()
	if err != nil {
		return nil, err
	}
	id = resolved
	opts.Proxy, _, err = proxyurl.Parse(opts.Proxy)
	if err != nil {
		return nil, err
	}
	if opts.Timeout <= 0 {
		opts.Timeout = 30 * time.Second
	}
	proxyHash := sha256.Sum256([]byte(opts.Proxy))
	key := fmt.Sprintf("%s|%s@%d|%s|%x|%s|%t|%t|%s|%s", id.Scope(), id.TemplateID, id.Revision, id.Language, proxyHash, opts.Timeout, opts.ChatGPTCookies, opts.NativeAPI, opts.TLSProfile.CacheKey(), opts.HeaderTimeout)
	waitCtx, cancel := context.WithTimeout(ctx, p.limits.Wait)
	defer cancel()
	for {
		if err := waitCtx.Err(); err != nil {
			return nil, err
		}
		p.mu.Lock()
		if id.AccountID > 0 && id.Generation < p.retired[id.AccountID] {
			p.mu.Unlock()
			return nil, ErrRetiredIdentity
		}
		if e := p.clients[key]; e != nil && !e.draining {
			lease := p.leaseLocked(key, e)
			p.mu.Unlock()
			return p.beginOperation(waitCtx, lease)
		}
		now := time.Now()
		active, overflow := 0, 0
		for _, isOverflow := range p.pending {
			if isOverflow {
				overflow++
			} else {
				active++
			}
		}
		oldestKey := ""
		var oldest *clientEntry
		for k, e := range p.clients {
			if e.refs == 0 && (e.draining || now.Sub(e.used) > p.limits.Idle) {
				p.removeLocked(k, e)
				continue
			}
			if e.overflow {
				overflow++
			} else if !e.draining {
				active++
			}
			if e.refs == 0 && (oldest == nil || e.used.Before(oldest.used)) {
				oldestKey, oldest = k, e
			}
		}
		if active >= p.limits.Clients && oldest != nil {
			if oldest.overflow {
				overflow--
			} else if !oldest.draining {
				active--
			}
			p.removeLocked(oldestKey, oldest)
		}
		jar := p.jars[id.Scope()]
		needJar := opts.ChatGPTCookies && jar == nil
		_, initializing := p.pending[key]
		canCreate := !initializing && !p.pendingJars[id.Scope()] && len(p.clients)+len(p.pending) < p.limits.Clients+p.limits.Overflow && (active < p.limits.Clients || overflow < p.limits.Overflow) && (!needJar || len(p.jars)+len(p.pendingJars) < p.limits.Jars)
		if canCreate {
			isOverflow := active >= p.limits.Clients
			p.pending[key] = isOverflow
			if needJar {
				p.pendingJars[id.Scope()] = true
			} else if jar != nil && opts.ChatGPTCookies {
				jar.attached++
			}
			p.mu.Unlock()
			client, preparedJar, initErr := p.prepareClient(waitCtx, id, opts, jar, needJar)
			p.mu.Lock()
			delete(p.pending, key)
			if needJar {
				delete(p.pendingJars, id.Scope())
			}
			p.signalLocked()
			if initErr == nil {
				initErr = waitCtx.Err()
			}
			if initErr == nil && id.AccountID > 0 && id.Generation < p.retired[id.AccountID] {
				initErr = ErrRetiredIdentity
			}
			if initErr != nil {
				if client != nil {
					client.GetClient().CloseIdleConnections()
				}
				if jar != nil && !needJar && opts.ChatGPTCookies {
					jar.attached--
					if jar.attached == 0 && jar.operations == 0 {
						delete(p.jars, id.Scope())
					}
				}
				p.mu.Unlock()
				return nil, initErr
			}
			jar = preparedJar
			if jar != nil {
				p.jars[id.Scope()] = jar
				if needJar {
					jar.attached++
				}
			}
			e := &clientEntry{id: id, client: client, jar: jar, overflow: isOverflow, used: now}
			p.clients[key] = e
			if id.Fallback {
				p.fallbacks++
			}
			lease := p.leaseLocked(key, e)
			p.mu.Unlock()
			return p.beginOperation(waitCtx, lease)
		}
		notify := p.notify
		p.mu.Unlock()
		select {
		case <-waitCtx.Done():
			p.mu.Lock()
			p.exhausted++
			p.mu.Unlock()
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, ErrPoolExhausted
		case <-notify:
		}
	}
}

// Capacity is reserved before I/O, so Redis delays for one identity never hold
// the global pool mutex or stall unrelated accounts.
func (p *Pool) prepareClient(ctx context.Context, id Identity, opts Options, jar *jarEntry, needJar bool) (*req.Client, *jarEntry, error) {
	if needJar {
		if p.store == nil {
			return nil, nil, fmt.Errorf("browser cookie store unavailable")
		}
		snapshot, err := p.store.Load(ctx, id.Scope())
		if err != nil {
			return nil, nil, err
		}
		managed, err := chatgptcookies.NewManagedJar(snapshot, p.limits.Cookie)
		if err != nil {
			return nil, nil, err
		}
		jar = &jarEntry{jar: managed, gate: make(chan struct{}, 1)}
	}
	var cookies http.CookieJar
	if opts.ChatGPTCookies {
		cookies = jar.jar
	} else {
		jar = nil
	}
	client, err := p.factory(id, opts, cookies)
	if err != nil {
		return nil, nil, err
	}
	if jar != nil {
		client.OnBeforeRequest(func(_ *req.Client, r *req.Request) error {
			syncCtx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
			defer cancel()
			return jar.jar.Synchronize(syncCtx, p.store)
		}).OnAfterResponse(func(_ *req.Client, r *req.Response) error {
			syncCtx, cancel := context.WithTimeout(r.Request.Context(), 2*time.Second)
			defer cancel()
			return jar.jar.Synchronize(syncCtx, p.store)
		})
	}
	return client, jar, nil
}

func (p *Pool) leaseLocked(key string, e *clientEntry) *Lease {
	e.refs++
	e.used = time.Now()
	l := &Lease{Identity: e.id, Client: e.client}
	if e.jar != nil {
		e.jar.operations++
		l.CookieJar = e.jar.jar
		l.gate = e.jar.gate
	}
	l.release = func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		e.refs--
		e.used = time.Now()
		if e.jar != nil {
			e.jar.operations--
		}
		if e.draining || e.overflow {
			p.removeLocked(key, e)
		}
		p.signalLocked()
	}
	return l
}

// A jar's baseline belongs to a whole operation. Serializing auxiliary browser
// operations prevents another request from advancing that baseline before an
// older response arrives. Native inference never uses this gate.
func (p *Pool) beginOperation(ctx context.Context, lease *Lease) (*Lease, error) {
	if err := ctx.Err(); err != nil {
		lease.Release()
		return nil, err
	}
	if lease.gate == nil {
		return lease, nil
	}
	select {
	case lease.gate <- struct{}{}:
	case <-ctx.Done():
		lease.Release()
		return nil, ctx.Err()
	}
	release := lease.release
	lease.release = func() { <-lease.gate; release() }
	if err := lease.CookieJar.Synchronize(ctx, p.store); err != nil {
		lease.Release()
		return nil, err
	}
	return lease, nil
}

func (p *Pool) Stats() Stats {
	p.mu.Lock()
	s := Stats{Jars: len(p.jars), Initializing: len(p.pending), Exhausted: p.exhausted, Fallbacks: p.fallbacks}
	for _, e := range p.clients {
		s.Leases += e.refs
		if e.draining {
			s.Draining++
		} else if e.overflow {
			s.Overflow++
		} else {
			s.Active++
		}
	}
	jars := make([]*chatgptcookies.Jar, 0, len(p.jars))
	for _, j := range p.jars {
		jars = append(jars, j.jar)
		if j.draining {
			s.DrainingJars++
		}
	}
	p.mu.Unlock()
	for _, jar := range jars {
		s.CookieBytes += jar.PayloadBytes()
	}
	return s
}
