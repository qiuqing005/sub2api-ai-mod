package service

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/browserid"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/proxyurl"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/google/uuid"
)

var ErrBrowserHandoverExpired = infraerrors.Conflict("PREAUTH_HANDOVER_EXPIRED", "browser authorization expired; authorize again to resume the pending account")
var ErrBrowserPreauthMismatch = infraerrors.Conflict("PREAUTH_CONTEXT_MISMATCH", "browser authorization context does not match")

type BrowserIdentityService struct {
	profiles      *TLSFingerprintProfileService
	store         BrowserIdentityStore
	settings      SettingRepository
	accounts      AccountRepository
	proxies       ProxyRepository
	pool          *browserid.Pool
	secret        []byte
	preauthCounts [6]atomic.Uint64
}

type browserAccountContextKey struct{}

func NewBrowserIdentityService(store BrowserIdentityStore, settings SettingRepository, accounts AccountRepository, proxies ProxyRepository, cfg *config.Config) (*BrowserIdentityService, error) {
	limits, err := browserid.LimitsFromEnvironment()
	if err != nil {
		return nil, err
	}
	pool, err := browserid.NewPool(limits, store, nil)
	if err != nil {
		return nil, err
	}
	var secret []byte
	if cfg != nil {
		secret = []byte(cfg.JWT.Secret)
	}
	return &BrowserIdentityService{store: store, settings: settings, accounts: accounts, proxies: proxies, pool: pool, secret: secret}, nil
}

func (s *BrowserIdentityService) Enabled(ctx context.Context) (bool, error) {
	if s == nil || s.settings == nil {
		return false, nil
	}
	v, err := s.settings.GetValue(ctx, extBrowserIdentity)
	if errors.Is(err, ErrSettingNotFound) {
		return true, nil
	}
	return v == "true", err
}
func (s *BrowserIdentityService) SetEnabled(ctx context.Context, enabled bool) error {
	v := "false"
	if enabled {
		v = "true"
	}
	if err := s.settings.Set(ctx, extBrowserIdentity, v); err != nil {
		return err
	}
	publishExtensionUpdates(map[string]string{extBrowserIdentity: v})
	return nil
}
func (s *BrowserIdentityService) Stats() browserid.Stats { return s.pool.Stats() }

// Read the switch and the identity generation together when the settings
// store shares the account database. No per-process TTL can fence a reset.
func (s *BrowserIdentityService) operationAccount(ctx context.Context, id int64) (*Account, error) {
	if repo, ok := s.settings.(interface {
		BrowserOperationAccount(context.Context, int64) (*Account, error)
	}); ok {
		return repo.BrowserOperationAccount(ctx, id)
	}
	enabled, err := s.Enabled(ctx)
	if err != nil || !enabled {
		return nil, err
	}
	return s.accounts.GetByID(ctx, id)
}

func (s *BrowserIdentityService) Metrics() string {
	stats := s.Stats()
	var out strings.Builder
	for _, m := range []struct {
		name  string
		value int
	}{
		{"req_pool_active_entries", stats.Active}, {"req_pool_overflow_in_use", stats.Overflow},
		{"req_pool_draining_entries", stats.Draining}, {"req_pool_initializing_entries", stats.Initializing},
		{"req_pool_in_flight_leases", stats.Leases}, {"cookie_store_jars", stats.Jars},
		{"cookie_store_draining_jars", stats.DrainingJars}, {"cookie_store_bytes", stats.CookieBytes},
	} {
		fmt.Fprintf(&out, "# TYPE sub2api_browser_%s gauge\nsub2api_browser_%s %d\n", m.name, m.name, m.value)
	}
	fmt.Fprintf(&out, "# TYPE sub2api_browser_req_pool_exhausted_total counter\nsub2api_browser_req_pool_exhausted_total %d\n", stats.Exhausted)
	fmt.Fprintf(&out, "# TYPE sub2api_browser_id_fallback_total counter\nsub2api_browser_id_fallback_total{reason=\"unknown_template\"} %d\n", stats.Fallbacks)
	out.WriteString("# TYPE sub2api_browser_preauth_state_total counter\n")
	for i, name := range []string{"unclaimed", "creating", "bound", "compensated", "idempotent_hit", "conflict"} {
		fmt.Fprintf(&out, "sub2api_browser_preauth_state_total{state=%q} %d\n", name, s.preauthCounts[i].Load())
	}
	return out.String()
}

func (s *BrowserIdentityService) AcquireAccount(ctx context.Context, a *Account) (context.Context, func(), error) {
	return s.acquireAccount(ctx, a, false, 0)
}

func (s *BrowserIdentityService) acquireAccount(ctx context.Context, a *Account, native bool, headerTimeout time.Duration) (context.Context, func(), error) {
	noop := func() {}
	if lease := browserid.Operation(ctx); lease != nil {
		if BrowserIdentityEligible(a) && a.ID > 0 && lease.Identity.PreAuthID == "" && lease.Identity.AccountID == a.ID {
			return ctx, noop, nil
		}
		return ctx, noop, browserid.ErrRetiredIdentity
	}
	if s == nil || a == nil || !BrowserIdentityEligible(a) {
		return ctx, noop, nil
	}
	current, err := s.operationAccount(ctx, a.ID)
	if err != nil {
		return ctx, noop, err
	}
	if current == nil {
		return ctx, noop, nil
	}
	if !BrowserIdentityEligible(current) || current.Platform != a.Platform || current.Type != a.Type || current.ID != a.ID {
		return ctx, noop, browserid.ErrRetiredIdentity
	}
	if current.GetExtraString("browser_id_mode") == "" || current.GetExtraString("browser_id_mode") == "off" {
		s.pool.RetireAccount(current.ID, browserNumber(current.Extra, "browser_id_gen"))
		return ctx, noop, nil
	}
	if current.GetExtraString("browser_id_handover_status") == "pending" {
		return ctx, noop, ErrBrowserHandoverExpired
	}
	if browserSubjectHash(a) != browserSubjectHash(current) || a.GetExtraString("browser_id_seed") != current.GetExtraString("browser_id_seed") {
		return ctx, noop, browserid.ErrRetiredIdentity
	}
	if (a.ProxyID == nil) != (current.ProxyID == nil) || (a.ProxyID != nil && *a.ProxyID != *current.ProxyID) {
		return ctx, noop, browserid.ErrRetiredIdentity
	}
	proxy, err := resolveConfiguredProxyURL(ctx, s.proxies, current.ProxyID, current.Proxy)
	if err != nil {
		return ctx, noop, err
	}
	id := BrowserIdentityForAccount(current)
	s.pool.RetireAccount(current.ID, id.Generation)
	lease, err := s.pool.Acquire(ctx, id, browserid.Options{
		Proxy: proxy, Timeout: 30 * time.Second, ChatGPTCookies: current.Platform == PlatformOpenAI,
		NativeAPI:     native || current.Platform == PlatformAntigravity || current.Platform == PlatformGemini,
		HeaderTimeout: headerTimeout, TLSProfile: s.profiles.ResolveTLSProfile(current),
	})
	if err != nil {
		return ctx, noop, err
	}
	if lease.Identity.Fallback {
		slog.Warn("browser_identity_fallback", "account_id", a.ID, "generation", id.Generation, "template", id.TemplateID)
	}
	slog.Debug("browser_identity_operation", "browser_id_enabled", true, "browser_id_fallback", lease.Identity.Fallback, "browser_id_subject", fmt.Sprintf("acct:%d", a.ID), "browser_id_gen", id.Generation, "browser_id_subj_hash", id.SubjectHash, "browser_id_tpl", fmt.Sprintf("%s@%d", lease.Identity.TemplateID, lease.Identity.Revision), "browser_id_lang", id.Language)
	return browserid.WithOperation(ctx, lease), lease.Release, nil
}

func ResetBrowserIdentityRecord(ctx context.Context, a *Account) error {
	if !BrowserIdentityEligible(a) || a.GetExtraString("browser_id_mode") == "" || a.GetExtraString("browser_id_mode") == "off" {
		return infraerrors.BadRequest("BROWSER_ID_DISABLED", "enable browser identity before resetting")
	}
	previous := *a
	previous.Extra = maps.Clone(a.Extra)
	return NormalizeBrowserIdentityRecord(withBrowserIdentityReset(ctx), &previous, a)
}
func (s *BrowserIdentityService) Reset(ctx context.Context, id int64) (*Account, error) {
	if enabled, err := s.Enabled(ctx); err != nil {
		return nil, err
	} else if !enabled {
		return nil, infraerrors.Conflict("BROWSER_IDENTITY_DISABLED", "Browser identity is disabled")
	}
	a, err := s.store.ResetIdentity(ctx, id)
	if err != nil {
		return nil, err
	}
	s.pool.RetireAccount(id, browserNumber(a.Extra, "browser_id_gen"))
	return a, nil
}

type BrowserPreauthInput struct {
	TargetAccountID int64  `json:"target_account_id"`
	Platform        string `json:"platform"`
	Mode            string `json:"browser_id_mode"`
	Template        string `json:"browser_id_template"`
	Language        string `json:"browser_id_lang"`
	ProxyID         *int64 `json:"proxy_id"`
}
type browserPreauthSession struct {
	TLSProfile         *tlsfingerprint.Profile `json:",omitempty"`
	TargetAccountID    int64
	ExpectedGeneration int64
	ID                 string
	Operator           string
	Platform           string
	ProxyHash          string
	Mode               string
	Seed               string
	CookieEpoch        string
	Identity           browserid.Identity
	State              string
	Authorized         bool
	Proof              map[string]string
	RequestDigest      string
	Attempt            string
	AttemptExpires     time.Time
	Expires            time.Time
	AccountID          int64
}

func (s *BrowserIdentityService) digest(value any) (string, error) {
	if len(s.secret) < 16 {
		return "", fmt.Errorf("browser identity deployment signing key is unavailable")
	}
	data, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	mac := hmac.New(sha256.New, s.secret)
	mac.Write([]byte("browser-identity-v1:"))
	mac.Write(data)
	return hex.EncodeToString(mac.Sum(nil)), nil
}
func browserProxyHash(proxy string) (string, error) {
	p, _, err := proxyurl.Parse(proxy)
	if err != nil {
		return "", err
	}
	h := sha256.Sum256([]byte(p))
	return hex.EncodeToString(h[:]), nil
}

func (s *BrowserIdentityService) Prepare(ctx context.Context, operator string, in BrowserPreauthInput) (string, error) {
	enabled, err := s.Enabled(ctx)
	if err != nil {
		return "", err
	}
	if !enabled {
		return "", infraerrors.Conflict("BROWSER_ID_GLOBAL_DISABLED", "browser identity is globally disabled")
	}
	if in.Mode != "auto" && in.Mode != "custom" {
		return "", infraerrors.BadRequest("BROWSER_ID_MODE_INVALID", "select an enabled browser identity mode")
	}
	switch in.Platform {
	case PlatformOpenAI, PlatformAnthropic, PlatformAntigravity, PlatformGemini, PlatformGrok:
	default:
		return "", infraerrors.BadRequest("BROWSER_ID_PLATFORM_INVALID", "platform has no browser authorization flow")
	}
	a := &Account{Platform: in.Platform, Type: AccountTypeOAuth, Extra: map[string]any{"browser_id_mode": in.Mode, "browser_id_template": in.Template, "browser_id_lang": in.Language}}
	if err := NormalizeBrowserIdentityRecord(ctx, nil, a); err != nil {
		return "", err
	}
	var expectedGeneration int64
	var tlsProfile *tlsfingerprint.Profile
	if in.TargetAccountID > 0 {
		current, err := s.accounts.GetByID(ctx, in.TargetAccountID)
		if err != nil {
			return "", err
		}
		if current.Platform != in.Platform || !BrowserIdentityEligible(current) {
			return "", ErrBrowserPreauthMismatch
		}
		expectedGeneration = browserNumber(current.Extra, "browser_id_gen")
		tlsProfile = s.profiles.ResolveTLSProfile(current)
		if tlsProfile != nil && tlsProfile.ValidationError != "" {
			return "", fmt.Errorf("account TLS profile unavailable")
		}
		// A reauthorization is a new isolated generation even when its subject is
		// not known until token exchange. It never borrows the current cookie jar.
		a.Extra["browser_id_gen"] = expectedGeneration + 1
	}
	proxy, err := resolveConfiguredProxyURL(ctx, s.proxies, in.ProxyID, nil)
	if err != nil {
		return "", err
	}
	hash, err := browserProxyHash(proxy)
	if err != nil {
		return "", err
	}
	id := "pa_" + uuid.NewString()
	identity := BrowserIdentityForAccount(a)
	identity.PreAuthID = id
	session := browserPreauthSession{ID: id, Operator: operator, Platform: in.Platform, ProxyHash: hash, Mode: in.Mode, Seed: identity.Seed, Identity: identity, State: "unclaimed", Expires: time.Now().Add(30 * time.Minute), TargetAccountID: in.TargetAccountID, ExpectedGeneration: expectedGeneration}
	session.TLSProfile = tlsProfile
	data, _ := json.Marshal(session)
	ok, err := s.store.SaveRecord(ctx, id, "", string(data), 30*time.Minute)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", ErrBrowserPreauthMismatch
	}
	// Reserve a bounded authorization slot before allocating a cookie snapshot.
	snapshot, err := s.store.Load(ctx, identity.Scope())
	if err != nil {
		return "", err
	}
	session.CookieEpoch = snapshot.Epoch
	updated, _ := json.Marshal(session)
	ok, err = s.store.SaveRecord(ctx, id, string(data), string(updated), 30*time.Minute)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", ErrBrowserPreauthMismatch
	}
	s.preauthCounts[0].Add(1)
	return id, nil
}

func (s *BrowserIdentityService) preauth(ctx context.Context, id, operator, platform string, proxyID *int64) (browserPreauthSession, string, string, error) {
	var session browserPreauthSession
	if !strings.HasPrefix(id, "pa_") || len(id) > 64 {
		return session, "", "", ErrBrowserPreauthMismatch
	}
	raw, err := s.store.Record(ctx, id)
	if err != nil {
		return session, "", "", err
	}
	if raw == "" {
		// PostgreSQL remains the authority after Redis eviction or a lost reply.
		account, loadErr := s.store.FindPreauthAccount(ctx, id)
		if loadErr != nil {
			return session, "", "", loadErr
		}
		if account == nil {
			return session, "", "", ErrBrowserHandoverExpired
		}
		saved, _ := account.Extra["browser_id_preauth_context"].(map[string]any)
		data, _ := json.Marshal(saved["session"])
		if json.Unmarshal(data, &session) != nil || session.ID != id {
			return session, "", "", ErrBrowserHandoverExpired
		}
		session.State, session.AccountID = "bound", account.ID
		session.Expires = time.Now().Add(24 * time.Hour)
		data, _ = json.Marshal(session)
		ok, saveErr := s.store.SaveRecord(ctx, id, "", string(data), 24*time.Hour)
		if saveErr != nil {
			return session, "", "", saveErr
		}
		if !ok {
			return session, "", "", ErrBrowserPreauthMismatch
		}
		raw = string(data)
	}
	if err := json.Unmarshal([]byte(raw), &session); err != nil {
		return session, "", "", err
	}
	if session.Operator != operator || session.Platform != platform || !session.Expires.After(time.Now()) {
		return session, "", "", ErrBrowserPreauthMismatch
	}
	proxy, err := resolveConfiguredProxyURL(ctx, s.proxies, proxyID, nil)
	if err != nil {
		return session, "", "", err
	}
	hash, err := browserProxyHash(proxy)
	if err != nil {
		return session, "", "", err
	}
	if hash != session.ProxyHash {
		return session, "", "", ErrBrowserPreauthMismatch
	}
	session.Identity.Seed = session.Seed
	return session, raw, proxy, nil
}

func (s *BrowserIdentityService) BeginPreauth(ctx context.Context, id, operator, platform string, proxyID *int64) (context.Context, func(), error) {
	session, _, proxy, err := s.preauth(ctx, id, operator, platform, proxyID)
	if err != nil {
		return ctx, func() {}, err
	}
	if session.State != "unclaimed" {
		return ctx, func() {}, ErrBrowserPreauthMismatch
	}
	enabled, err := s.Enabled(ctx)
	if err != nil {
		return ctx, func() {}, err
	}
	if !enabled {
		return ctx, func() {}, infraerrors.Conflict("BROWSER_ID_GLOBAL_DISABLED", "browser identity is globally disabled")
	}
	options := browserid.Options{Proxy: proxy, Timeout: 30 * time.Second, ChatGPTCookies: platform == PlatformOpenAI,
		NativeAPI: platform == PlatformAntigravity || platform == PlatformGemini, TLSProfile: session.TLSProfile}
	if platform == PlatformGrok {
		options.HeaderTimeout = 30 * time.Second
	}
	lease, err := s.pool.Acquire(ctx, session.Identity, options)
	if err != nil {
		return ctx, func() {}, err
	}
	return browserid.WithOperation(ctx, lease), lease.Release, nil
}

// RecordAuthorization stores only keyed proofs, never bearer/password values.
func (s *BrowserIdentityService) RecordAuthorization(ctx context.Context, id, operator, platform string, proxyID *int64, tokens map[string]any) error {
	proof := map[string]string{}
	keys := []string{"access_token", "refresh_token", "chatgpt_account_id", "chatgpt_user_id", "org_uuid", "account_uuid", "email_address", "sub", "team_id"}
	if platform == PlatformAntigravity || platform == PlatformGemini {
		keys = append(keys, "email")
	}
	for _, key := range keys {
		if value, ok := tokens[key].(string); ok && value != "" {
			digest, err := s.digest(value)
			if err != nil {
				return err
			}
			proof[key] = digest
		}
	}
	if proof["access_token"] == "" && proof["refresh_token"] == "" {
		return nil
	}
	session, raw, _, err := s.preauth(ctx, id, operator, platform, proxyID)
	if err != nil {
		return err
	}
	if session.State != "unclaimed" {
		return ErrBrowserPreauthMismatch
	}
	session.Authorized = true
	session.Proof = proof
	data, _ := json.Marshal(session)
	ok, err := s.store.SaveRecord(ctx, id, raw, string(data), time.Until(session.Expires))
	if err != nil {
		return err
	}
	if !ok {
		return ErrBrowserPreauthMismatch
	}
	return nil
}

func (s *BrowserIdentityService) ClaimAccount(ctx context.Context, id, operator string, a *Account, groups []int64) (*Account, error) {
	if a.ID != 0 {
		return nil, ErrBrowserPreauthMismatch
	}
	return s.claimAccount(ctx, id, operator, a, groups, nil)
}

func (s *BrowserIdentityService) ClaimReauthorization(ctx context.Context, id, operator string, a *Account, requestedExtra map[string]any) (*Account, error) {
	if a.ID <= 0 {
		return nil, ErrBrowserPreauthMismatch
	}
	return s.claimAccount(ctx, id, operator, a, nil, requestedExtra)
}

func (s *BrowserIdentityService) claimAccount(ctx context.Context, id, operator string, a *Account, groups []int64, requestedExtra map[string]any) (result *Account, resultErr error) {
	if !BrowserIdentityEligible(a) {
		return nil, ErrBrowserPreauthMismatch
	}
	defer func() {
		if errors.Is(resultErr, ErrBrowserPreauthMismatch) {
			s.preauthCounts[5].Add(1)
		}
	}()
	session, _, _, err := s.preauth(ctx, id, operator, a.Platform, a.ProxyID)
	if err != nil {
		return nil, err
	}
	if !session.Authorized || session.TargetAccountID != a.ID {
		return nil, ErrBrowserPreauthMismatch
	}
	for key, proof := range session.Proof {
		value := a.GetCredential(key)
		if key == "org_uuid" || key == "account_uuid" || key == "email_address" {
			value = a.GetExtraString(key)
		}
		actual, err := s.digest(value)
		if err != nil {
			return nil, err
		}
		if !hmac.Equal([]byte(actual), []byte(proof)) {
			return nil, ErrBrowserPreauthMismatch
		}
	}
	sortedGroups := append([]int64(nil), groups...)
	sort.Slice(sortedGroups, func(i, j int) bool { return sortedGroups[i] < sortedGroups[j] })
	extra := StripBrowserIdentityExtra(a.Extra)
	delete(extra, "codex_fingerprint_seed")
	var request any = struct {
		Account any
		Groups  []int64
	}{struct {
		Name, Platform, Type  string
		Credentials, Extra    map[string]any
		ProxyHash             string
		Concurrency, Priority int
		Rate                  *float64
		Expires               *time.Time
		Notes                 *string
		LoadFactor            *int
		AutoPause             bool
	}{a.Name, a.Platform, a.Type, a.Credentials, extra, session.ProxyHash, a.Concurrency, a.Priority, a.RateMultiplier, a.ExpiresAt, a.Notes, a.LoadFactor, a.AutoPauseOnExpired}, sortedGroups}
	if a.ID > 0 {
		request = struct {
			ID                 int64
			Type, ProxyHash    string
			Credentials, Extra map[string]any
		}{a.ID, a.Type, session.ProxyHash, a.Credentials, requestedExtra}
	}
	digest, err := s.digest(request)
	if err != nil {
		return nil, err
	}
	attempt := uuid.NewString()
	for i := 0; i < 4; i++ {
		current, raw, _, err := s.preauth(ctx, id, operator, a.Platform, a.ProxyID)
		if err != nil {
			return nil, err
		}
		session = current
		if session.RequestDigest != "" && session.RequestDigest != digest {
			return nil, ErrBrowserPreauthMismatch
		}
		if session.State == "creating" && session.AttemptExpires.After(time.Now()) {
			return nil, infraerrors.Conflict("PREAUTH_BUSY", "authorization handover is in progress; retry the same request")
		}
		session.State = "creating"
		session.Attempt = attempt
		session.AttemptExpires = time.Now().Add(15 * time.Second)
		session.RequestDigest = digest
		session.Expires = time.Now().Add(24 * time.Hour)
		data, _ := json.Marshal(session)
		ok, err := s.store.SaveRecord(ctx, id, raw, string(data), 24*time.Hour)
		if err != nil {
			return nil, err
		}
		if ok {
			s.preauthCounts[1].Add(1)
			break
		}
		if i == 3 {
			return nil, ErrBrowserPreauthMismatch
		}
	}
	// Renew ownership while PostgreSQL or Redis is slow. Losing the lease prevents
	// completion but cannot create duplicates because PostgreSQL owns uniqueness.
	renewCtx, stopRenew := context.WithCancel(context.WithoutCancel(ctx))
	renewDone := make(chan struct{})
	go func() {
		defer close(renewDone)
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-renewCtx.Done():
				return
			case <-ticker.C:
				s.advanceAttempt(renewCtx, id, attempt, "creating", 0)
			}
		}
	}()
	defer func() { stopRenew(); <-renewDone }()
	account, err := s.store.FindPreauthAccount(ctx, id)
	if err != nil {
		return nil, err
	}
	if account == nil {
		identity := session.Identity
		if a.Extra == nil {
			a.Extra = map[string]any{}
		}
		a.Extra["browser_id_mode"], a.Extra["browser_id_seed"], a.Extra["browser_id_gen"] = session.Mode, session.Seed, identity.Generation
		a.Extra["browser_id_template"], a.Extra["browser_id_revision"], a.Extra["browser_id_lang"] = identity.TemplateID, identity.Revision, identity.Language
		a.Extra["browser_id_preauth_id"], a.Extra["browser_id_handover_status"] = id, "pending"
		a.Extra["browser_id_preauth_context"] = map[string]any{"operator": operator, "platform": a.Platform, "proxy_hash": session.ProxyHash, "digest": digest, "session": session}
		a.Extra["browser_id_resume_schedulable"] = a.Schedulable
		a.Schedulable = false
		var saveErr error
		if session.TargetAccountID > 0 {
			saveErr = s.store.RebindPending(withBrowserIdentityHandover(ctx), a, session.ExpectedGeneration)
		} else {
			saveErr = s.store.CreatePending(withBrowserIdentityHandover(ctx), a, groups)
		}
		if saveErr != nil {
			// A commit may have succeeded even when its acknowledgement was lost.
			account, err = s.store.FindPreauthAccount(ctx, id)
			if err != nil {
				return nil, err
			}
			if account == nil {
				s.advanceAttempt(context.WithoutCancel(ctx), id, attempt, "unclaimed", 0)
				return nil, saveErr
			}
		} else {
			account = a
		}
	} else {
		s.preauthCounts[4].Add(1)
	}
	saved, _ := account.Extra["browser_id_preauth_context"].(map[string]any)
	if saved["operator"] != operator || saved["digest"] != digest || saved["proxy_hash"] != session.ProxyHash {
		return nil, ErrBrowserPreauthMismatch
	}
	if account.GetExtraString("browser_id_preauth_id") != id || browserNumber(account.Extra, "browser_id_gen") != session.Identity.Generation {
		return nil, ErrBrowserPreauthMismatch
	}
	if account.GetExtraString("browser_id_handover_status") == "pending" {
		snapshot, err := s.store.Load(ctx, session.Identity.Scope())
		if err != nil {
			return nil, err
		}
		// An expired source must never be replaced by an empty newly allocated jar.
		if snapshot.Epoch != session.CookieEpoch {
			return nil, ErrBrowserHandoverExpired
		}
		if err := s.store.Bootstrap(ctx, id, BrowserIdentityForAccount(account).Scope(), snapshot); err != nil {
			return nil, err
		}
		if err := s.store.MarkReady(ctx, account.ID, id, session.Identity.Generation); err != nil {
			return nil, err
		}
	}
	s.pool.RetireAccount(account.ID, session.Identity.Generation)
	if err := s.advanceAttempt(ctx, id, attempt, "bound", account.ID); err != nil {
		return nil, err
	}
	return s.accounts.GetByID(ctx, account.ID)
}

func (s *BrowserIdentityService) advanceAttempt(ctx context.Context, id, attempt, state string, accountID int64) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	for i := 0; i < 3; i++ {
		raw, err := s.store.Record(ctx, id)
		if err != nil {
			return err
		}
		var session browserPreauthSession
		if raw == "" || json.Unmarshal([]byte(raw), &session) != nil || session.Attempt != attempt {
			return ErrBrowserPreauthMismatch
		}
		if session.State != "creating" {
			return ErrBrowserPreauthMismatch
		}
		session.State = state
		session.AccountID = accountID
		session.AttemptExpires = time.Now().Add(15 * time.Second)
		if state == "bound" {
			session.Expires = time.Now().Add(24 * time.Hour)
		}
		data, _ := json.Marshal(session)
		ok, err := s.store.SaveRecord(ctx, id, raw, string(data), 24*time.Hour)
		if err != nil {
			return err
		}
		if ok {
			if state == "bound" {
				s.preauthCounts[2].Add(1)
			}
			if state == "unclaimed" {
				s.preauthCounts[3].Add(1)
			}
			return nil
		}
	}
	return ErrBrowserPreauthMismatch
}
