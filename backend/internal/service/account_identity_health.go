package service

import (
	"context"
	"encoding/json"
	"maps"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/browserid"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/google/uuid"
)

const identityHistoryKey = "browser_id_history"
const identityHistoryLimit = 8

// History contains only public preferences. A previous credential, cookie jar
// or identity seed must never be resurrected by a configuration restore.
type BrowserIdentityVersion struct {
	Generation int64  `json:"generation"`
	Mode       string `json:"mode"`
	Template   string `json:"template"`
	Revision   int    `json:"revision"`
	Language   string `json:"language"`
	SavedAt    string `json:"saved_at"`
	Restorable bool   `json:"restorable"`
}

func browserVersion(a *Account) BrowserIdentityVersion {
	mode := a.GetExtraString("browser_id_mode")
	if mode == "" {
		mode = "off"
	}
	return BrowserIdentityVersion{
		Generation: browserNumber(a.Extra, "browser_id_gen"), Mode: mode,
		Template: a.GetExtraString("browser_id_template"), Revision: int(browserNumber(a.Extra, "browser_id_revision")),
		Language: a.GetExtraString("browser_id_lang"),
	}
}

func (v BrowserIdentityVersion) valid() bool {
	if v.Generation < 1 {
		return false
	}
	if v.Mode == "off" {
		return true
	}
	_, lang := browserid.Language(v.Language)
	tmpl, found := browserid.LookupTemplate(v.Template, v.Revision)
	return (v.Mode == "auto" || v.Mode == "custom") && lang && found && tmpl.Status == "verified"
}

func browserHistory(a *Account) []BrowserIdentityVersion {
	history := []BrowserIdentityVersion{}
	if raw := a.Extra[identityHistoryKey]; raw != nil {
		data, err := json.Marshal(raw)
		if err != nil || json.Unmarshal(data, &history) != nil || history == nil {
			return []BrowserIdentityVersion{}
		}
	}
	return history[:min(len(history), identityHistoryLimit)]
}

func recordBrowserVersion(current, next *Account, rebind bool) {
	if current == nil || rebind || !BrowserIdentityEligible(next) || browserSubjectHash(current) != browserSubjectHash(next) {
		delete(next.Extra, identityHistoryKey)
		return
	}
	gen := browserNumber(current.Extra, "browser_id_gen")
	if gen < 1 || gen == browserNumber(next.Extra, "browser_id_gen") {
		return
	}
	version := browserVersion(current)
	version.SavedAt = time.Now().UTC().Format(time.RFC3339Nano)
	prev := browserHistory(current)
	next.Extra[identityHistoryKey] = append([]BrowserIdentityVersion{version}, prev[:min(len(prev), identityHistoryLimit-1)]...)
}

func canRestoreBrowserVersion(a *Account, version BrowserIdentityVersion) bool {
	current := browserVersion(a)
	return BrowserIdentityEligible(a) && a.GetExtraString("browser_id_handover_status") != "pending" &&
		version.Generation < current.Generation && version.valid() &&
		(version.Mode != current.Mode || version.Mode != "off" && (version.Template != current.Template ||
			version.Revision != current.Revision || version.Language != current.Language))
}

// RestoreBrowserIdentityRecord runs while holding the account row lock.
func RestoreBrowserIdentityRecord(ctx context.Context, a *Account, generation, expected int64) error {
	if expected < 1 || browserNumber(a.Extra, "browser_id_gen") != expected {
		return infraerrors.Conflict("BROWSER_ID_STALE", "Account changed. Refresh before restoring.")
	}
	for _, v := range browserHistory(a) {
		if v.Generation != generation || !canRestoreBrowserVersion(a, v) {
			continue
		}
		next := *a
		next.Extra = maps.Clone(a.Extra)
		next.Extra["browser_id_mode"] = v.Mode
		if v.Mode != "off" {
			next.Extra["browser_id_lang"], next.Extra["browser_id_template"] = v.Language, v.Template
		}
		if err := NormalizeBrowserIdentityRecord(withBrowserIdentityReset(ctx), a, &next); err != nil {
			return err
		}
		if v.Mode != "off" {
			// An automatic binding normally chooses a new template on reset.
			next.Extra["browser_id_template"], next.Extra["browser_id_revision"] = v.Template, v.Revision
		}
		a.Extra = next.Extra
		return nil
	}
	return infraerrors.Conflict("BROWSER_ID_VERSION_UNAVAILABLE", "Saved configuration is missing, incompatible or already active.")
}

type AccountIdentityHealth struct {
	AccountID int64 `json:"account_id"`
	Browser   struct {
		BrowserIdentityVersion
		State string `json:"state"`
	} `json:"browser"`
	TLS struct {
		ProfileID int64  `json:"profile_id"`
		State     string `json:"state"`
	} `json:"tls"`
	Codex struct {
		Mode         string `json:"mode"`
		Experimental bool   `json:"experimental"`
		Compression  string `json:"compression"`
	} `json:"codex"`
	Session AntigravitySessionStats  `json:"session"`
	History []BrowserIdentityVersion `json:"history"`
	Issues  []string                 `json:"issues"`
}

func browserHealthState(a *Account, enabled bool) string {
	v := browserVersion(a)
	switch {
	case !BrowserIdentityEligible(a):
		return "unsupported"
	case !enabled:
		return "global_off"
	case a.GetExtraString("browser_id_handover_status") == "pending":
		return "pending"
	case v.Mode == "off":
		return "disabled"
	}
	if _, err := uuid.Parse(a.GetExtraString("browser_id_seed")); err != nil ||
		a.GetExtraString("browser_id_subject_hash") != browserSubjectHash(a) ||
		v.Generation < 1 || (v.Mode != "auto" && v.Mode != "custom") {
		return "invalid"
	}
	if _, ok := browserid.Language(v.Language); !ok {
		return "invalid"
	}
	if !v.valid() {
		return "fallback"
	}
	return "active"
}

func (s *BrowserIdentityService) tlsHealthState(a *Account) string {
	if !a.IsTLSFingerprintEnabled() {
		return "disabled"
	}
	id := a.GetTLSFingerprintProfileID()
	if id == 0 {
		return "unbound"
	}
	if s.profiles == nil || id < 0 {
		return "unverified"
	}
	p := s.profiles.GetProfileByID(id)
	switch {
	case p == nil:
		return "missing"
	case p.UniquePerAccount && p.AccountID != a.ID:
		return "wrong_owner"
	case p.ValidationError != "":
		return "unverified"
	default:
		return "active"
	}
}

func (s *BrowserIdentityService) IdentityHealth(ctx context.Context, id int64) (*AccountIdentityHealth, error) {
	account, err := s.accounts.GetByID(ctx, id)
	if err != nil {
		return nil, err
	}
	return s.identityHealth(ctx, account)
}

func (s *BrowserIdentityService) identityHealth(ctx context.Context, a *Account) (*AccountIdentityHealth, error) {
	enabled, err := s.Enabled(ctx)
	if err != nil {
		return nil, err
	}
	result := &AccountIdentityHealth{AccountID: a.ID, Issues: []string{}, History: browserHistory(a)}
	result.Browser.BrowserIdentityVersion = browserVersion(a)
	result.Browser.State = browserHealthState(a, enabled)
	switch result.Browser.State {
	case "invalid", "fallback", "pending":
		result.Issues = append(result.Issues, "browser_"+result.Browser.State)
	}
	for i, v := range result.History {
		result.History[i].Restorable = enabled && canRestoreBrowserVersion(a, v)
	}
	if BrowserIdentityEligible(a) {
		result.TLS.ProfileID = a.GetTLSFingerprintProfileID()
	}
	result.TLS.State = s.tlsHealthState(a)
	if result.TLS.State != "active" && result.TLS.State != "disabled" {
		result.Issues = append(result.Issues, "tls_"+result.TLS.State)
	}
	result.Codex.Mode = string(a.GetCodexFingerprintMode())
	result.Codex.Experimental = codexFingerprintConvergenceEnabled(a)
	switch {
	case !a.IsOpenAIOAuthLike() || a.IsShadow():
		result.Codex.Compression = "unsupported"
	case !extensionEnabled(extCodexZstd):
		result.Codex.Compression = "global_off"
	case a.IsCodexRequestCompressionEnabled():
		result.Codex.Compression = "explicit"
	case codexRequestBodyCompressionEnabled(nil, a, "/v1/responses"):
		result.Codex.Compression = "automatic"
	default:
		result.Codex.Compression = "disabled"
	}
	if result.Codex.Experimental && a.GetCodexFingerprintMode() == codexFingerprintFull {
		result.Issues = append(result.Issues, "codex_scope_limited")
	}
	result.Session = antigravitySessions.snapshot(a.ID)
	result.Session.Enabled = a.antigravityIdentityOptions().reuse
	return result, nil
}

func (s *BrowserIdentityService) RestoreVersion(ctx context.Context, id, generation, expected int64) (*AccountIdentityHealth, error) {
	if enabled, err := s.Enabled(ctx); err != nil {
		return nil, err
	} else if !enabled {
		return nil, infraerrors.Conflict("BROWSER_IDENTITY_DISABLED", "Browser identity is disabled")
	}
	a, err := s.store.RestoreIdentity(ctx, id, generation, expected)
	if err != nil {
		return nil, err
	}
	s.pool.RetireAccount(id, browserNumber(a.Extra, "browser_id_gen"))
	return s.identityHealth(ctx, a)
}
