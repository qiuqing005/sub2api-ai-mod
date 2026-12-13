package service

import (
	"container/list"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sync"
	"time"
)

const balanceReuseWindow = time.Minute

type balanceObservation struct {
	at     time.Time
	newAPI *NewAPIBalanceReading
	usd    *float64
	kind   string
}

type balanceCacheEntry struct {
	id          string
	until       time.Time
	observation balanceObservation
}

type sharedBalanceCache struct {
	mu    sync.Mutex
	order list.List
	items map[string]*list.Element
	// Concurrent probes for the same route must check the cache before the
	// origin budget. Never hold the LRU mutex across a network call.
	gates [64]sync.Mutex
}

func balanceDigest(parts ...any) string {
	raw, _ := json.Marshal(parts)
	hash := sha256.Sum256(raw)
	return hex.EncodeToString(hash[:])
}

func balanceKeys(a *Account, site, proxy, token string) (string, string) {
	route := balanceDigest(site, a.Platform, newAPIBalanceMode(a), a.ProxyID, proxy, a.GetHeaderOverrides(),
		a.GetCredential("organization"), a.GetCredential("tenant_id"), a.GetCredential("project_id"))
	return route, balanceDigest(route, token)
}

func (c *sharedBalanceCache) lock(id string) func() {
	gate := &c.gates[(int(id[0])*31+int(id[1]))%len(c.gates)]
	gate.Lock()
	return gate.Unlock
}

func (c *sharedBalanceCache) remove(id string) {
	if e := c.items[id]; e != nil {
		c.order.Remove(e)
		delete(c.items, id)
	}
}

func (c *sharedBalanceCache) put(id string, value balanceObservation, ttl time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.items == nil {
		c.items = make(map[string]*list.Element)
	}
	if e := c.items[id]; e != nil && e.Value.(balanceCacheEntry).observation.at.After(value.at) {
		return
	}
	c.remove(id)
	if len(c.items) >= 4096 {
		c.remove(c.order.Back().Value.(balanceCacheEntry).id)
	}
	c.items[id] = c.order.PushFront(balanceCacheEntry{id, value.at.Add(ttl), value})
}

func (c *sharedBalanceCache) get(id string, now time.Time) (balanceObservation, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e := c.items[id]; e != nil {
		entry := e.Value.(balanceCacheEntry)
		if now.Before(entry.until) && !now.Before(entry.observation.at) {
			c.order.MoveToFront(e)
			return entry.observation, true
		}
		c.remove(id)
	}
	return balanceObservation{}, false
}

func (c *sharedBalanceCache) forget(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.remove(id)
}

func (c *sharedBalanceCache) rememberNewAPI(route, id string, at time.Time, reading *NewAPIBalanceReading, interval int) {
	c.put(id, balanceObservation{at: at, newAPI: reading}, 2*time.Duration(interval)*time.Minute)
	if reading.WalletGroup == "" || reading.WalletRemaining == nil {
		return
	}
	// Only authenticated site+owner pairs form a wallet. Never place key
	// limits, usage, expiry or subscription data in the cross-key entry.
	wallet := &NewAPIBalanceReading{WalletGroup: reading.WalletGroup, WalletRemaining: reading.WalletRemaining,
		WalletUsed: reading.WalletUsed, DisplayUnit: reading.DisplayUnit, QuotaPerUnit: reading.QuotaPerUnit}
	c.put(balanceDigest(route, reading.WalletGroup), balanceObservation{at: at, newAPI: wallet}, balanceReuseWindow)
}

func (c *sharedBalanceCache) newAPIObservation(route, id string, now time.Time) (balanceObservation, bool) {
	own, ok := c.get(id, now)
	if !ok || own.newAPI == nil {
		return balanceObservation{}, false
	}
	if now.Sub(own.at) < balanceReuseWindow {
		return own, true
	}
	r := own.newAPI
	if r.WalletGroup == "" || r.KeyUnlimited == nil || !*r.KeyUnlimited || r.KeyRemaining != nil {
		return balanceObservation{}, false
	}
	return c.get(balanceDigest(route, r.WalletGroup), now)
}
