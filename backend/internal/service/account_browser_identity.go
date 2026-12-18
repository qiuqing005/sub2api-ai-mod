package service

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/browserid"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/google/uuid"
)

type browserIdentityWriteKey struct{}
type browserIdentityWrite struct {
	Reset    bool
	Handover bool
}

func WithBrowserIdentityEdit(ctx context.Context) context.Context {
	return context.WithValue(ctx, browserIdentityWriteKey{}, browserIdentityWrite{})
}
func withBrowserIdentityReset(ctx context.Context) context.Context {
	return context.WithValue(ctx, browserIdentityWriteKey{}, browserIdentityWrite{Reset: true})
}
func withBrowserIdentityHandover(ctx context.Context) context.Context {
	return context.WithValue(ctx, browserIdentityWriteKey{}, browserIdentityWrite{Handover: true})
}

func BrowserIdentityEligible(a *Account) bool {
	// Gate on the login method. Relay, service-account and signing-key
	// credentials are not interactive logins, even if they mint bearer tokens.
	return a != nil && a.Platform != "" && !a.IsShadow() && a.IsOAuth()
}

// Defaults apply once at creation. Never reinterpret an existing account's
// settings on the request path or replace a pending authorization.
func defaultBrowserMode(extra map[string]any) string {
	if mode, present := extra["browser_id_mode"]; present {
		value, _ := mode.(string)
		return value
	}
	if extensionEnabled(extBrowserAuto) && extensionEnabled(extBrowserIdentity) {
		return "auto"
	}
	return ""
}

func BrowserEnvironmentEditable(a *Account) bool {
	return BrowserIdentityEligible(a) && a.GetExtraString("browser_id_handover_status") != "pending"
}

// A cross-channel edit never copies a template, seed, cookie or TLS profile.
// nil means keep; enabling an already configured browser keeps its preferences.
type AccountEnvironmentPatch struct {
	Browser *bool `json:"browser"`
	TLS     *bool `json:"tls"`
}

func (p *AccountEnvironmentPatch) Apply(a *Account) {
	if p == nil || !BrowserEnvironmentEditable(a) {
		return
	}
	if a.Extra == nil {
		a.Extra = make(map[string]any)
	}
	if p.Browser != nil {
		mode := a.GetExtraString("browser_id_mode")
		if !*p.Browser {
			a.Extra["browser_id_mode"] = "off"
		} else if mode == "" || mode == "off" {
			a.Extra["browser_id_mode"] = "auto"
		}
	}
	if p.TLS != nil {
		a.Extra["enable_tls_fingerprint"] = *p.TLS
	}
}

func browserAccountSubjectNamespace(a *Account) string {
	if a == nil {
		return ""
	}
	switch a.Platform {
	case PlatformGemini:
		if sub := strings.TrimSpace(a.GetCredential("sub")); sub != "" {
			return fmt.Sprintf("gemini:sub:%q", sub)
		}
		if email := strings.ToLower(strings.TrimSpace(a.GetCredential("email"))); email != "" {
			return fmt.Sprintf("gemini:email:%q", email)
		}
	case PlatformAntigravity:
		if email := strings.ToLower(strings.TrimSpace(a.GetCredential("email"))); email != "" {
			return fmt.Sprintf("antigravity:%q", email)
		}
	case PlatformOpenAI:
		if id := a.GetChatGPTAccountID(); id != "" {
			return fmt.Sprintf("openai:%q:%q", id, a.GetCredential("chatgpt_user_id"))
		}
	case PlatformAnthropic:
		org, account, email := a.GetExtraString("org_uuid"), a.GetExtraString("account_uuid"), a.GetExtraString("email_address")
		if org != "" || account != "" || email != "" {
			return fmt.Sprintf("claude:%q:%q:%q", org, account, email)
		}
	case PlatformGrok:
		if sub := a.GetCredential("sub"); sub != "" {
			return fmt.Sprintf("grok:%q:%q", sub, a.GetCredential("team_id"))
		}
	}
	return ""
}

func browserSubjectHash(a *Account) string {
	namespace := browserAccountSubjectNamespace(a)
	if namespace == "" {
		return "none"
	}
	h := sha256.Sum256([]byte(namespace))
	return fmt.Sprintf("%x", h[:16])
}

func browserNumber(extra map[string]any, key string) int64 {
	switch n := extra[key].(type) {
	case int:
		return int64(n)
	case int64:
		return n
	case float64:
		if n >= 0 && n <= float64(1<<53) && n == math.Trunc(n) {
			return int64(n)
		}
	case json.Number:
		v, _ := n.Int64()
		return v
	}
	return 0
}

func StripBrowserIdentityExtra(extra map[string]any) map[string]any {
	out := maps.Clone(extra)
	for key := range out {
		if strings.HasPrefix(key, "browser_id_") {
			delete(out, key)
		}
	}
	return out
}

// NormalizeBrowserIdentityRecord runs under the repository's row lock. Only
// explicit admin writes may change the three public options; all other keys
// are system-owned, and unrelated refreshes preserve the stored generation.
func NormalizeBrowserIdentityRecord(ctx context.Context, current, next *Account) error {
	write, editing := ctx.Value(browserIdentityWriteKey{}).(browserIdentityWrite)
	incoming := next.Extra
	if incoming == nil {
		incoming = map[string]any{}
	}
	out := StripBrowserIdentityExtra(incoming)
	if out == nil {
		out = map[string]any{}
	}
	if current != nil {
		for k, v := range current.Extra {
			if strings.HasPrefix(k, "browser_id_") {
				out[k] = v
			}
		}
	}
	if !BrowserIdentityEligible(next) {
		// A full edit or mixed bulk edit must not erase a legacy Key binding
		// or assign a new one to an account that cannot use it.
		for _, key := range []string{"enable_tls_fingerprint", "tls_fingerprint_profile_id"} {
			delete(out, key)
			if current != nil {
				if value, ok := current.Extra[key]; ok {
					out[key] = value
				}
			}
		}
		if current != nil && !BrowserIdentityEligible(current) {
			next.Extra = out
			return nil
		}
	}
	if current == nil || editing {
		for _, key := range []string{"browser_id_mode", "browser_id_template", "browser_id_lang"} {
			if value, ok := incoming[key]; ok {
				out[key] = value
			} else if current == nil {
				delete(out, key)
			}
		}
	}
	if current == nil && !write.Handover && BrowserEnvironmentEditable(next) && defaultBrowserMode(incoming) == "auto" {
		out["browser_id_mode"] = "auto"
	}
	if write.Handover {
		for k, v := range incoming {
			if strings.HasPrefix(k, "browser_id_") {
				out[k] = v
			}
		}
	}
	next.Extra = out
	mode, _ := out["browser_id_mode"].(string)
	if mode == "" {
		mode = "off"
	}
	if mode != "off" && mode != "auto" && mode != "custom" {
		return infraerrors.BadRequest("BROWSER_ID_MODE_INVALID", "invalid browser identity mode")
	}
	if mode != "off" && !BrowserIdentityEligible(next) {
		if current != nil && BrowserIdentityEligible(current) {
			mode = "off"
		} else {
			return infraerrors.BadRequest("BROWSER_ID_PLATFORM_INVALID", "browser identity is not available for this account")
		}
	}
	gen := browserNumber(out, "browser_id_gen")
	if mode == "off" && gen == 0 && out[identityHistoryKey] == nil && out["browser_id_seed"] == nil &&
		(current == nil || current.GetExtraString("browser_id_mode") == "" || current.GetExtraString("browser_id_mode") == "off") {
		return nil
	}
	oldSubject := "none"
	if current != nil {
		oldSubject = browserSubjectHash(current)
	}
	subject := browserSubjectHash(next)
	changedSubject := current != nil && subject != oldSubject
	// An explicit credential replacement without a stable subject is still a
	// rebind. Identical retries do not rotate it again.
	unknownRebind := current != nil && editing && subject == "none" && (current.GetCredential("access_token") != next.GetCredential("access_token") || current.GetCredential("refresh_token") != next.GetCredential("refresh_token"))
	if mode == "off" {
		rebind := changedSubject || unknownRebind || write.Handover
		if current != nil && (rebind || (current.GetExtraString("browser_id_mode") != "off" && current.GetExtraString("browser_id_mode") != "")) {
			gen = browserNumber(current.Extra, "browser_id_gen") + 1
			if gen <= 0 || gen > 1<<53 {
				return fmt.Errorf("browser identity generation overflow")
			}
			out["browser_id_gen"] = gen
		}
		if rebind && !write.Handover {
			delete(out, "browser_id_seed")
			delete(out, "browser_id_subject_hash")
		}
		out["browser_id_mode"] = "off"
		recordBrowserVersion(current, next, rebind)
		return nil
	}
	seed, _ := out["browser_id_seed"].(string)
	modeChanged := current != nil && mode != current.GetExtraString("browser_id_mode")
	lang, _ := out["browser_id_lang"].(string)
	if lang == "" {
		lang = "en-US"
	}
	if _, ok := browserid.Language(lang); !ok {
		return infraerrors.BadRequest("BROWSER_ID_LANGUAGE_INVALID", "unsupported browser language")
	}
	template, _ := out["browser_id_template"].(string)
	configChanged := current != nil && (lang != current.GetExtraString("browser_id_lang") || (mode == "custom" && template != current.GetExtraString("browser_id_template")))
	rotate := !write.Handover && (write.Reset || changedSubject || unknownRebind || modeChanged || configChanged)
	if seed == "" || write.Reset || (!write.Handover && (changedSubject || unknownRebind) && mode == "auto") {
		seed = uuid.NewString()
	}
	if _, err := uuid.Parse(seed); err != nil {
		return fmt.Errorf("invalid managed browser identity seed")
	}
	if gen < 1 {
		gen = 1
	} else if rotate {
		gen++
	}
	if gen <= 0 || gen > 1<<53 {
		return fmt.Errorf("browser identity generation overflow")
	}
	if mode == "auto" && (template == "" || rotate || (current == nil && !write.Handover)) {
		template = browserid.ChooseTemplate(seed).ID
	}
	revision := int(browserNumber(out, "browser_id_revision"))
	if revision < 1 || configChanged || modeChanged {
		revision = 1
	}
	if mode == "custom" && (current == nil || configChanged || modeChanged) {
		if _, ok := browserid.LookupTemplate(template, revision); !ok {
			return infraerrors.BadRequest("BROWSER_ID_TEMPLATE_INVALID", "select a verified browser template")
		}
	}
	out["browser_id_seed"], out["browser_id_gen"], out["browser_id_mode"] = seed, gen, mode
	out["browser_id_template"], out["browser_id_revision"], out["browser_id_lang"] = template, revision, lang
	out["browser_id_subject_hash"] = subject
	recordBrowserVersion(current, next, write.Handover || unknownRebind || changedSubject)
	return nil
}

func BrowserIdentityForAccount(a *Account) browserid.Identity {
	return browserid.Identity{AccountID: a.ID, Generation: browserNumber(a.Extra, "browser_id_gen"), SubjectHash: browserSubjectHash(a), Seed: a.GetExtraString("browser_id_seed"), TemplateID: a.GetExtraString("browser_id_template"), Revision: int(browserNumber(a.Extra, "browser_id_revision")), Language: a.GetExtraString("browser_id_lang")}
}

// PreserveBrowserRefreshSubject rejects account swaps hidden in token refresh
// and preserves stable fields omitted by the upstream refresh response.
func PreserveBrowserRefreshSubject(current *Account, credentials map[string]any) (map[string]any, error) {
	if !BrowserIdentityEligible(current) {
		return credentials, nil
	}
	merged := maps.Clone(credentials)
	if merged == nil {
		merged = map[string]any{}
	}
	keys := []string{"chatgpt_account_id", "chatgpt_user_id", "sub", "team_id"}
	if current.Platform == PlatformAntigravity || current.Platform == PlatformGemini {
		keys = append(keys, "email")
	}
	for _, k := range keys {
		v, ok := merged[k]
		text, isString := v.(string)
		if ok && v != nil && !isString {
			return nil, infraerrors.BadRequest("BROWSER_ID_SUBJECT_INVALID", "upstream subject must be a string")
		}
		if !ok || v == nil || text == "" {
			if old, ok := current.Credentials[k]; ok {
				merged[k] = old
			}
		}
	}
	next := *current
	next.Credentials = merged
	old, new := browserSubjectHash(current), browserSubjectHash(&next)
	if old != "none" && new != old {
		return nil, infraerrors.Conflict("BROWSER_ID_REFRESH_SUBJECT_CHANGED", "upstream account changed; reauthorize explicitly")
	}
	return merged, nil
}
