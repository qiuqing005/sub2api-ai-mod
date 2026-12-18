package service

import (
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/browserid"
	"github.com/gin-gonic/gin"
)

// Use fixed enums only. A later transport attempt replaces the entire observation.
type UsageIdentityObservation struct {
	Transport    string `json:"transport,omitempty"`
	Profile      string `json:"profile,omitempty"`
	Session      string `json:"session,omitempty"`
	CodexMode    string `json:"codex_mode,omitempty"`
	Experimental *bool  `json:"experimental,omitempty"`
	Compression  string `json:"compression,omitempty"`
}

const usageIdentityKey = "usage_identity_observation"

func snapshotUsageIdentity(c *gin.Context) *UsageIdentityObservation {
	if c == nil {
		return nil
	}
	v, _ := c.Get(usageIdentityKey)
	if obs, ok := v.(UsageIdentityObservation); ok && obs.Transport != "" {
		return &obs
	}
	return nil
}

func observeUsageIdentity(c *gin.Context, a *Account, req *http.Request, profile, session string) {
	if c == nil || a == nil || req == nil || !UsageInspectionEnabled() {
		return
	}
	obs := UsageIdentityObservation{Profile: profile, Session: session, Transport: "http"}
	if req.URL != nil && strings.HasSuffix(strings.TrimRight(req.URL.Path, "/"), "/responses/compact") {
		obs.Transport = "compact"
	}
	if a.IsOpenAIOAuthLike() {
		obs.CodexMode = string(a.GetCodexFingerprintMode())
		enabled := codexFingerprintConvergenceEnabled(codexAccountIdentitySource(c, a))
		obs.Experimental = &enabled
	}
	switch strings.ToLower(req.Header.Get("Content-Encoding")) {
	case "zstd":
		obs.Compression = "zstd"
	case "gzip":
		obs.Compression = "gzip"
	case "", "identity":
		obs.Compression = "none"
	}
	c.Set(usageIdentityKey, obs)
}

type AntigravitySessionStats struct {
	Enabled        bool   `json:"enabled"`
	Attempts       uint64 `json:"attempts"`
	Reused         uint64 `json:"reused"`
	NewSessions    uint64 `json:"new_sessions"`
	MissingKey     uint64 `json:"missing_key"`
	MissingSession uint64 `json:"missing_session"`
}

type sessionWindow struct {
	AntigravitySessionStats
	last time.Time
	seen map[string]time.Time
}

type sessionObservations struct {
	mu       sync.Mutex
	accounts map[int64]*sessionWindow
}

var antigravitySessions sessionObservations

// Bound memory even when every request has a new ID. Only the existing
// account/key-scoped, opaque value is retained, never the caller's session.
func (s *sessionObservations) record(id, keyID int64, scoped string, hasSession bool, now time.Time) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.accounts == nil {
		s.accounts = make(map[int64]*sessionWindow)
	}
	w := s.accounts[id]
	if w == nil {
		if len(s.accounts) >= 1024 {
			var oldest int64
			for k, entry := range s.accounts {
				if oldest == 0 || entry.last.Before(s.accounts[oldest].last) {
					oldest = k
				}
			}
			delete(s.accounts, oldest)
		}
		w = &sessionWindow{seen: make(map[string]time.Time)}
		s.accounts[id] = w
	}
	w.last = now
	w.Attempts++
	if keyID <= 0 {
		w.MissingKey++
		return "missing_key"
	}
	if !hasSession {
		w.MissingSession++
		return "missing_session"
	}
	last, known := w.seen[scoped]
	if !known && len(w.seen) >= 128 {
		var oldest string
		for k, t := range w.seen {
			if oldest == "" || t.Before(w.seen[oldest]) {
				oldest = k
			}
		}
		delete(w.seen, oldest)
	}
	w.seen[scoped] = now
	if known && now.Sub(last) < 30*time.Minute {
		w.Reused++
		return "reused"
	}
	w.NewSessions++
	return "new"
}

func (s *sessionObservations) snapshot(id int64) AntigravitySessionStats {
	s.mu.Lock()
	defer s.mu.Unlock()
	if w := s.accounts[id]; w != nil {
		return w.AntigravitySessionStats
	}
	return AntigravitySessionStats{}
}

type sessionObservationKey struct{}
type sessionObservation struct {
	accountID, keyID int64
	scoped           string
	hasSession       bool
}

func observeAntigravityUsage(c *gin.Context, a *Account, req *http.Request) {
	profile := "standard"
	if browserid.Operation(req.Context()) != nil {
		profile = "browser"
	} else if a.IsTLSFingerprintEnabled() {
		profile = "account_tls"
	}
	reason := "disabled"
	if v, ok := req.Context().Value(sessionObservationKey{}).(sessionObservation); ok && v.accountID == a.ID && v.scoped != "" {
		reason = antigravitySessions.record(a.ID, v.keyID, v.scoped, v.hasSession, time.Now())
	}
	observeUsageIdentity(c, a, req, profile, reason)
}
