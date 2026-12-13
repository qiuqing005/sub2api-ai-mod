package sealedtemp

import (
	"cmp"
	"errors"
	"os"
	"slices"
	"sync"
	"time"
)

// All sizes include ciphertext, authentication tags and block alignment.
// Extra is zero when overflow is disabled.
type Config struct {
	Base, Extra, MinFree int64
	Preallocate          bool
}

const maxCapacity = int64(1 << 40)

var shared = &pool{cfg: Config{Base: 4 << 30, MinFree: 5 << 30}}

func Configure(cfg Config) { shared.configure(cfg) }
func Snapshot() Stats      { return shared.stats() }

type Stats struct {
	Locked    int64  `json:"locked_bytes"`
	Used      int64  `json:"used_bytes"`
	Overflow  int64  `json:"overflow_bytes"`
	Peak      int64  `json:"peak_bytes"`
	Fallbacks uint64 `json:"fallbacks"`
	State     string `json:"state"`
}

type extent struct{ start, size int64 }

type pool struct {
	mu           sync.Mutex
	cfg          Config
	arena        *os.File
	free         []extent
	locked, lent int64
	demand       int64 // private files, including allocations in progress
	pending      int64
	working      bool
	retryAfter   time.Time
	peak         int64
	fallbacks    uint64
}

func (p *pool) stats() Stats {
	p.mu.Lock()
	defer p.mu.Unlock()
	private := p.demand - p.pending
	state := "on_demand"
	switch {
	case p.locked != 0 && (!p.cfg.Preallocate || p.locked != p.cfg.Base):
		state = "draining"
	case p.working:
		state = "preparing"
	case p.locked != 0:
		state = "ready"
	case !p.retryAfter.IsZero():
		state = "unavailable"
	case p.cfg.Preallocate:
		state = "draining"
	}
	return Stats{
		Locked: p.locked, Used: p.lent + private,
		Overflow: max(0, private-max(0, p.cfg.Base-p.locked)),
		Peak:     p.peak, Fallbacks: p.fallbacks, State: state,
	}
}

func (p *pool) configure(cfg Config) {
	if cfg.Base <= 0 || cfg.Base > maxCapacity || cfg.Extra < 0 || cfg.Extra > maxCapacity ||
		cfg.MinFree < 0 || cfg.MinFree > maxCapacity {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.cfg != cfg {
		p.cfg = cfg
		p.retryAfter = time.Time{}
	}
	p.reconcile()
}

// Called under mu. Do not allocate a replacement alongside the old arena,
// or wait for filesystem operations on the settings / admission path.
func (p *pool) reconcile() {
	if p.working || p.lent > 0 || p.pending > 0 {
		return
	}
	if p.arena != nil {
		if p.cfg.Preallocate && p.locked == p.cfg.Base {
			return
		}
		old := p.arena
		p.arena, p.free, p.locked = nil, nil, 0
		p.working = true
		go func() {
			_ = old.Close()
			p.mu.Lock()
			defer p.mu.Unlock()
			p.working = false
			p.reconcile()
		}()
		return
	}
	if !p.cfg.Preallocate || p.demand > p.cfg.Extra || time.Now().Before(p.retryAfter) {
		return
	}
	p.working = true
	cfg := p.cfg
	go func() {
		f, err := allocate(cfg.Base, cfg.MinFree, 0)
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.cfg != cfg {
			if f != nil {
				p.mu.Unlock()
				_ = f.Close()
				p.mu.Lock()
			}
			p.working = false
			p.reconcile()
			return
		}
		p.working = false
		if err != nil {
			p.retryAfter = time.Now().Add(time.Minute)
			return
		}
		p.retryAfter = time.Time{}
		p.arena, p.locked = f, cfg.Base
		p.free = []extent{{size: cfg.Base}}
	}()
}

func allocate(size, floor, pending int64) (*os.File, error) {
	f, err := os.CreateTemp("", "sub2api-buffer-*")
	if err != nil {
		return nil, err
	}
	if err = os.Remove(f.Name()); err != nil {
		_ = f.Close()
		_ = os.Remove(f.Name())
		return nil, err
	}
	if err = reserveSpace(f, size, floor, pending); err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

type lease struct {
	pool    *pool
	arena   *os.File
	parts   []extent
	private *os.File
	demand  int64
}

// An allocation can span several holes in the arena plus a private tail.
// Only the tail acquires additional disk blocks, released by closing its fd.
func (p *pool) acquire(size int64) (lease, error) {
	p.mu.Lock()
	p.reconcile()
	cfg := p.cfg
	available := int64(0)
	if cfg.Preallocate && p.locked == cfg.Base {
		available = p.locked - p.lent
	}
	n := min(size, available)
	extra := size - n
	if p.working || size <= 0 || extra > cfg.Base+cfg.Extra-p.locked-p.demand {
		p.mu.Unlock()
		return lease{}, errCapacity
	}
	l := lease{pool: p, arena: p.arena, demand: extra}
	for n > 0 {
		i := len(p.free) - 1
		e := &p.free[i]
		take := min(n, e.size)
		l.parts = append(l.parts, extent{e.start, take})
		e.start += take
		e.size -= take
		if e.size == 0 {
			p.free = p.free[:i]
		}
		p.lent += take
		n -= take
	}
	if extra > 0 {
		other := p.pending
		p.pending += extra
		p.demand += extra
		p.mu.Unlock()
		f, err := allocate(extra, cfg.MinFree, other)
		p.mu.Lock()
		p.pending -= extra
		if err != nil {
			l.refund()
			p.mu.Unlock()
			return lease{}, err
		}
		l.private = f
	}
	p.peak = max(p.peak, p.lent+p.demand-p.pending)
	p.mu.Unlock()
	return l, nil
}

func (l *lease) close() error {
	var err error
	if l.private != nil {
		err = l.private.Close()
	}
	l.pool.mu.Lock()
	defer l.pool.mu.Unlock()
	l.refund()
	return err
}

func (l *lease) refund() {
	p := l.pool
	p.demand -= l.demand
	for _, e := range l.parts {
		p.lent -= e.size
		p.free = append(p.free, e)
	}
	if len(l.parts) > 0 {
		slices.SortFunc(p.free, func(a, b extent) int { return cmp.Compare(a.start, b.start) })
		out := p.free[:0]
		for _, e := range p.free {
			if i := len(out) - 1; i >= 0 && out[i].start+out[i].size == e.start {
				out[i].size += e.size
			} else {
				out = append(out, e)
			}
		}
		p.free = out
	}
	p.reconcile()
}

func (p *pool) fallback() {
	p.mu.Lock()
	p.fallbacks++
	p.mu.Unlock()
}

// Each read or write traverses the lease in order. A frame may cross an
// extent boundary, including the boundary between the arena and private fd.
type cursor struct {
	index int
	pos   int64
}

func (c *cursor) transfer(l *lease, buf []byte, write bool) error {
	for len(buf) > 0 {
		f, part := l.private, extent{size: l.demand}
		if c.index < len(l.parts) {
			f, part = l.arena, l.parts[c.index]
		}
		if f == nil || c.index > len(l.parts) || c.pos >= part.size {
			return errCapacity
		}
		n := min(int64(len(buf)), part.size-c.pos)
		var err error
		if write {
			_, err = f.WriteAt(buf[:n], part.start+c.pos)
		} else {
			_, err = f.ReadAt(buf[:n], part.start+c.pos)
		}
		if err != nil {
			return err
		}
		buf = buf[n:]
		c.pos += n
		if c.pos == part.size {
			c.index++
			c.pos = 0
		}
	}
	return nil
}

var errCapacity = errors.New("temporary storage capacity exceeded")
