package sealedtemp

// UsageBytes reads active leases (Stats.Used) and their configured ceiling
// together. Idle preallocated space and pending private files are not in use.
func UsageBytes() (used, limit int64) {
	return shared.usageBytes()
}

func (p *pool) usageBytes() (used, limit int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.lent + (p.demand - p.pending), p.cfg.Base + p.cfg.Extra
}
