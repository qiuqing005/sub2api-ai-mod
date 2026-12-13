package sealedtemp

import (
	"bytes"
	"fmt"
	"os"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

func waitState(t *testing.T, p *pool, state string) {
	t.Helper()
	require.Eventually(t, func() bool { return p.stats().State == state }, 5*time.Second, time.Millisecond)
}

func testPool(t *testing.T, cfg Config) *pool {
	t.Helper()
	p := &pool{}
	p.configure(cfg)
	t.Cleanup(func() {
		p.configure(Config{Base: 1 << 20})
		waitState(t, p, "on_demand")
		require.Zero(t, p.stats().Used)
	})
	return p
}

func TestDiskPoolCombinations(t *testing.T) {
	const unit = 1 << 20
	for _, pre := range []bool{false, true} {
		for _, extra := range []int64{0, unit} {
			t.Run(fmt.Sprintf("pre=%t/extra=%d", pre, extra), func(t *testing.T) {
				p := testPool(t, Config{Base: unit, Extra: extra, Preallocate: pre})
				if pre {
					waitState(t, p, "ready")
					p.mu.Lock()
					arena := p.arena
					p.mu.Unlock()
					info, err := arena.Stat()
					require.NoError(t, err)
					require.GreaterOrEqual(t, info.Sys().(*syscall.Stat_t).Blocks*512, int64(unit))
					_, err = os.Stat(arena.Name())
					require.ErrorIs(t, err, os.ErrNotExist)
					require.Equal(t, int64(unit), p.stats().Locked)
				} else {
					require.Zero(t, p.stats().Locked)
				}
				// The extra GCM tag pushes an exact 1 MiB payload beyond the base.
				f, err := p.open(unit)
				if extra == 0 {
					require.ErrorIs(t, err, errCapacity)
					require.EqualValues(t, 1, p.stats().Fallbacks)
					require.Zero(t, p.stats().Used)
					f, err = p.open(unit - 4096)
				}
				require.NoError(t, err)
				defer f.Close()
				raw := bytes.Repeat([]byte("x"), int(f.limit))
				_, err = f.Write(raw)
				require.NoError(t, err)
				got, err := f.Bytes()
				require.NoError(t, err)
				require.Equal(t, raw, got)
				s := p.stats()
				require.Equal(t, s.Used, s.Peak)
				if extra > 0 {
					require.EqualValues(t, 4096, s.Overflow)
					require.NotNil(t, f.lease.private)
				}
				if pre && extra == 0 {
					require.Nil(t, f.lease.private)
				}
				_, err = p.open(unit)
				require.ErrorIs(t, err, errCapacity)
				fd := f.lease.private
				require.NoError(t, f.Close())
				require.NoError(t, f.Close())
				if fd != nil {
					_, err = fd.Stat()
					require.ErrorIs(t, err, os.ErrClosed)
				}
				require.Zero(t, p.stats().Overflow)
				require.Zero(t, p.stats().Used)
				require.Equal(t, s.Peak, p.stats().Peak)
			})
		}
	}
}

func TestDiskPoolHolesAndOnlineResize(t *testing.T) {
	const unit = 128 << 10
	p := testPool(t, Config{Base: 3 * unit, Preallocate: true})
	waitState(t, p, "ready")
	makeFile := func(n int64) *File {
		f, err := p.open(n - 128)
		require.NoError(t, err)
		t.Cleanup(func() { _ = f.Close() })
		return f
	}
	a, b, c := makeFile(unit), makeFile(unit), makeFile(unit)
	_, err := b.Write([]byte("other request"))
	require.NoError(t, err)
	require.NoError(t, a.Close())
	require.NoError(t, c.Close())
	d := makeFile(2 * unit)
	require.Len(t, d.lease.parts, 2)
	raw := bytes.Repeat([]byte("ab"), unit-64)
	_, err = d.Write(raw[:unit])
	require.NoError(t, err)
	p.configure(Config{Base: unit, Preallocate: true})
	require.Equal(t, "draining", p.stats().State)
	_, err = p.open(unit / 2)
	require.ErrorIs(t, err, errCapacity)
	_, err = d.Write(raw[unit:])
	require.NoError(t, err)
	got, err := d.Bytes()
	require.NoError(t, err)
	require.Equal(t, raw, got)
	require.NoError(t, d.Close())
	got, err = b.Bytes()
	require.NoError(t, err)
	require.Equal(t, "other request", string(got))
	require.NoError(t, b.Close())
	waitState(t, p, "ready")
	require.EqualValues(t, unit, p.stats().Locked)
	e := makeFile(unit)
	p.configure(Config{Base: unit})
	_, err = e.Write([]byte("still usable"))
	require.NoError(t, err)
	got, err = e.Bytes()
	require.NoError(t, err)
	require.Equal(t, "still usable", string(got))
	require.NoError(t, e.Close())
	waitState(t, p, "on_demand")
	require.Zero(t, p.stats().Locked)
}

func TestDiskPoolNoSpaceAndFailedTail(t *testing.T) {
	p := testPool(t, Config{Base: 1 << 20, Preallocate: true, MinFree: maxCapacity})
	waitState(t, p, "unavailable")
	require.Zero(t, p.stats().Locked)
	_, err := p.open(1)
	require.ErrorIs(t, err, errCapacity)
	require.Zero(t, p.stats().Used)
	p.configure(Config{Base: 1 << 20, Extra: 1 << 20, Preallocate: true})
	waitState(t, p, "ready")
	t.Setenv("TMPDIR", t.TempDir()+"/missing")
	_, err = p.open(1 << 20)
	require.Error(t, err)
	require.EqualValues(t, 2, p.stats().Fallbacks)
	require.Zero(t, p.stats().Used)
	f, err := p.open(1<<20 - 4096)
	require.NoError(t, err)
	require.NoError(t, f.Close())
}

func TestDiskPoolRejectsMemoryBackedTemp(t *testing.T) {
	var fs unix.Statfs_t
	if unix.Statfs("/dev/shm", &fs) != nil || uint32(fs.Type) != unix.TMPFS_MAGIC {
		t.Skip("no tmpfs mount")
	}
	t.Setenv("TMPDIR", "/dev/shm")
	p := testPool(t, Config{Base: 1 << 20, Preallocate: true})
	waitState(t, p, "unavailable")
	_, err := p.open(65536)
	require.ErrorIs(t, err, errCapacity)
	require.Zero(t, p.stats().Locked)
	require.Zero(t, p.stats().Used)
}

func TestDiskPoolToggleDuringActivity(t *testing.T) {
	p := testPool(t, Config{Base: 4 << 20})
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			for j := range 35 {
				if i == 0 {
					p.configure(Config{Base: int64(1+j%4) << 20, Preallocate: j%3 != 0, Extra: 1 << 20})
					continue
				}
				f, err := p.open(65537)
				if err == errCapacity {
					continue
				}
				if err != nil {
					t.Error(err)
					return
				}
				raw := bytes.Repeat([]byte{byte(i), byte(j)}, 32768)
				_, err = f.Write(raw)
				got, readErr := f.Bytes()
				closeErr := f.Close()
				if err != nil || readErr != nil || closeErr != nil || !bytes.Equal(got, raw) {
					t.Errorf("live resize: write=%v read=%v close=%v", err, readErr, closeErr)
					return
				}
			}
		})
	}
	wg.Wait()
	p.configure(Config{Base: 2 << 20, Preallocate: true})
	waitState(t, p, "ready")
	require.EqualValues(t, 2<<20, p.stats().Locked)
	require.Zero(t, p.stats().Used)
}

func TestDiskPoolConcurrent(t *testing.T) {
	const unit = 128 << 10
	p := testPool(t, Config{Base: 4 * unit, Extra: 4 * unit, Preallocate: true})
	waitState(t, p, "ready")
	var start, done sync.WaitGroup
	const clients = 32
	start.Add(clients)
	done.Add(clients)
	gate := make(chan struct{})
	for i := range clients {
		go func() {
			defer done.Done()
			f, err := p.open(unit - 128)
			start.Done()
			if err == errCapacity {
				return
			}
			if err != nil {
				t.Error(err)
				return
			}
			defer f.Close()
			<-gate
			raw := bytes.Repeat([]byte{byte(i + 1)}, unit-128)
			if _, err := f.Write(raw); err != nil {
				t.Error(err)
				return
			}
			got, err := f.Bytes()
			if err != nil || !bytes.Equal(got, raw) {
				t.Errorf("lease %d did not round-trip: %v", i, err)
			}
		}()
	}
	start.Wait()
	s := p.stats()
	close(gate)
	done.Wait()
	require.EqualValues(t, 8*unit, s.Used)
	require.EqualValues(t, 4*unit, s.Overflow)
	require.EqualValues(t, clients-8, s.Fallbacks)
	require.Zero(t, p.stats().Used)
}
