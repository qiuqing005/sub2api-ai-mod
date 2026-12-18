package service

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/Wei-Shaw/sub2api/internal/pkg/antigravity"
	"github.com/Wei-Shaw/sub2api/internal/pkg/browserid"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tidwall/gjson"
)

const (
	antigravitySessionReuseKey            = "antigravity_session_id_reuse"
	antigravityFingerprintCleaningKey     = "antigravity_fingerprint_cleaning"
	antigravityFingerprintConvergenceKey  = "antigravity_fingerprint_convergence"
	antigravityExperimentalConvergenceKey = "antigravity_experimental_fingerprint_convergence"
	antigravityIdentityContextKey         = "antigravity_request_identity"
)

type antigravityIdentityOptions struct {
	reuse, clean, converge, experimental bool
}

func (a *Account) antigravityIdentityOptions() antigravityIdentityOptions {
	if a == nil || a.Platform != PlatformAntigravity || a.Type != AccountTypeOAuth || !extensionEnabled(extAntigravity) {
		return antigravityIdentityOptions{}
	}
	flag := func(key string) bool { value, _ := a.Extra[key].(bool); return value }
	return antigravityIdentityOptions{
		reuse:        flag(antigravitySessionReuseKey),
		clean:        flag(antigravityFingerprintCleaningKey),
		converge:     flag(antigravityFingerprintConvergenceKey),
		experimental: flag(antigravityExperimentalConvergenceKey),
	}
}

func (o antigravityIdentityOptions) enabled() bool {
	return o.reuse || o.clean || o.converge || o.experimental
}

type antigravityRequestIdentity struct {
	session string
	nonce   string
}

type antigravityIdentityContext struct{}

// Capture identity before protocol conversion discards client metadata. Never
// derive a conversation from prompt text, an IP address, or a user-only ID.
func stageAntigravityRequestIdentity(c *gin.Context, account *Account, body []byte) {
	if c == nil || !account.antigravityIdentityOptions().enabled() {
		return
	}
	if _, exists := c.Get(antigravityIdentityContextKey); exists {
		return
	}
	c.Set(antigravityIdentityContextKey, antigravityRequestIdentity{
		session: antigravityClientSession(c, body), nonce: uuid.NewString(),
	})
}

func antigravityClientSession(c *gin.Context, body []byte) string {
	valid := func(value string) string {
		value = strings.TrimSpace(value)
		if len(value) > 512 || strings.ContainsAny(value, "\r\n\x00") {
			return ""
		}
		return value
	}
	if c != nil && c.Request != nil {
		for _, key := range []string{"session-id", "session_id", "conversation-id", "conversation_id", "x-session-id", "thread-id", "thread_id"} {
			if value := valid(c.GetHeader(key)); value != "" {
				return value
			}
		}
	}
	for _, path := range []string{"sessionId", "session_id", "conversation_id", "conversation.id", "metadata.session_id", "metadata.conversation_id", "client_metadata.session_id", "client_metadata.thread_id"} {
		value := gjson.GetBytes(body, path)
		if value.Type == gjson.String {
			if session := valid(value.Str); session != "" {
				return session
			}
		}
	}
	if parsed := ParseMetadataUserID(gjson.GetBytes(body, "metadata.user_id").String()); parsed != nil {
		return valid(parsed.SessionID)
	}
	return ""
}

func antigravityIdentityForRequest(ctx context.Context, c *gin.Context, account *Account, body []byte) antigravityRequestIdentity {
	stageAntigravityRequestIdentity(c, account, body)
	if c != nil {
		if value, ok := c.Get(antigravityIdentityContextKey); ok {
			if identity, ok := value.(antigravityRequestIdentity); ok {
				return identity
			}
		}
	}
	if identity, ok := ctx.Value(antigravityIdentityContext{}).(antigravityRequestIdentity); ok {
		return identity
	}
	return antigravityRequestIdentity{nonce: uuid.NewString()}
}

// A deterministic namespace needs no cache, database writes, or expiry worker.
// Unknown callers and missing conversation IDs use a request-local nonce instead.
func antigravityScopedSession(accountID, apiKeyID int64, identity antigravityRequestIdentity, reuse bool) string {
	source := identity.nonce
	if reuse && apiKeyID > 0 && identity.session != "" {
		source = identity.session
	}
	encoded, _ := json.Marshal([]any{"antigravity-session-v1", accountID, apiKeyID, source})
	digest := sha256.Sum256(encoded)
	n := binary.BigEndian.Uint64(digest[:8]) & 0x7fffffffffffffff
	return "-" + strconv.FormatUint(n, 10)
}

func normalizeAntigravityIdentityBody(body []byte, options antigravityIdentityOptions, session string) ([]byte, error) {
	return normalizeAntigravityEnvelope(body, options, session, len(body) >= 64<<10)
}

// Only the two outer objects are edited. Borrow large immutable values for
// this call and keep the original decoder for ambiguous keys and offsets.
func borrowedEnvelopeFields(body []byte) (map[string]json.RawMessage, bool) {
	obj := gjson.Parse(openAIWSPayloadStringView(body))
	if !obj.IsObject() {
		return nil, false
	}
	out := make(map[string]json.RawMessage)
	ok := true
	obj.ForEach(func(key, value gjson.Result) bool {
		start, end := value.Index, value.Index+len(value.Raw)
		if start <= 0 || end > len(body) || len(value.Raw) == 0 || body[start] != value.Raw[0] || strings.Contains(key.Raw, `\`) {
			ok = false
			return false
		}
		if _, duplicate := out[key.Str]; duplicate {
			ok = false
			return false
		}
		out[key.Str] = body[start:end:end]
		return true
	})
	return out, ok
}

func normalizeAntigravityEnvelope(body []byte, options antigravityIdentityOptions, session string, borrow bool) ([]byte, error) {
	if !options.enabled() {
		return body, nil
	}
	var envelope, request map[string]json.RawMessage
	borrow = borrow && json.Valid(body) && utf8.Valid(body)
	if borrow {
		envelope, borrow = borrowedEnvelopeFields(body)
		if borrow {
			request, borrow = borrowedEnvelopeFields(envelope["request"])
		}
	}
	if !borrow {
		envelope, request = nil, nil
		if json.Unmarshal(body, &envelope) != nil ||
			json.Unmarshal(envelope["request"], &request) != nil || request == nil {
			return nil, fmt.Errorf("invalid Antigravity request envelope")
		}
	}
	if options.reuse || options.converge || options.experimental {
		request["sessionId"], _ = json.Marshal(session)
	}
	// Only transport metadata is removed. Contents, system instructions, tool
	// definitions/results and thought signatures stay raw JSON, preserving large
	// integers and avoiding one full-body scan/copy per removed field.
	if options.clean || options.experimental {
		for _, key := range []string{
			"client_metadata", "clientMetadata", "user_agent", "userAgent", "device_id", "installation_id",
		} {
			delete(request, key)
		}
	}
	if options.converge || options.experimental {
		envelope["userAgent"] = json.RawMessage(`"antigravity"`)
		// Attempts have distinct request IDs; session identity remains stable.
		envelope["requestId"], _ = json.Marshal("agent-" + uuid.NewString())
	}
	// klno-style projection is opt-in: keep one canonical session field instead
	// of copying Codex/Claude-specific aliases into the Google request schema.
	if options.experimental {
		for _, key := range []string{
			"session_id", "conversation_id", "conversationId", "thread_id",
		} {
			delete(request, key)
		}
	}
	if options.clean || options.experimental {
		var metadata map[string]json.RawMessage
		if json.Unmarshal(request["metadata"], &metadata) == nil && metadata != nil {
			for _, key := range []string{"user_id", "device_id", "installation_id", "user_agent", "client_version"} {
				delete(metadata, key)
			}
			if options.experimental {
				for _, key := range []string{"session_id", "conversation_id", "thread_id"} {
					delete(metadata, key)
				}
			}
			request["metadata"], _ = json.Marshal(metadata)
		}
	}
	if borrow {
		// Marshal the nested object once, retaining encoding/json escaping,
		// number precision and deterministic key order.
		outer := make(map[string]any, len(envelope))
		for k, v := range envelope {
			outer[k] = v
		}
		outer["request"] = request
		return json.Marshal(outer)
	}
	var err error
	envelope["request"], err = json.Marshal(request)
	if err != nil {
		return nil, err
	}
	return json.Marshal(envelope)
}

func (s *AntigravityGatewayService) newAntigravityAPIRequest(ctx context.Context, c *gin.Context, account *Account, baseURL, action, token string, body []byte) (*http.Request, error) {
	options := account.antigravityIdentityOptions()
	if options.enabled() {
		identity := antigravityIdentityForRequest(ctx, c, account, body)
		keyID := getAPIKeyIDFromContext(c)
		session := antigravityScopedSession(account.ID, keyID, identity, options.reuse)
		var err error
		body, err = normalizeAntigravityIdentityBody(body, options, session)
		if err != nil {
			return nil, err
		}
		if options.reuse {
			ctx = context.WithValue(ctx, sessionObservationKey{}, sessionObservation{
				accountID: account.ID, keyID: keyID, scoped: session, hasSession: identity.session != "",
			})
		}
	}
	// Construct an allowlisted header set; client credentials, forwarding IPs,
	// tracing and unrelated platform headers are not copied into this request.
	req, err := antigravity.NewAPIRequestWithURL(ctx, baseURL, action, token, body)
	if err != nil {
		return nil, err
	}
	if options.experimental {
		if action == "streamGenerateContent" {
			req.Header.Set("Accept", "text/event-stream")
		} else {
			req.Header.Set("Accept", "application/json")
		}
	}
	return req, nil
}

func (s *AntigravityGatewayService) doAntigravityRequest(upstream HTTPUpstream, req *http.Request, proxyURL string, account *Account, observers ...*gin.Context) (*http.Response, error) {
	if len(observers) > 0 && observers[0] != nil {
		observeAntigravityUsage(observers[0], account, req)
		return observeGatewayUpstream(observers[0], func() (*http.Response, error) {
			observeWire(observers[0], req, 0, nil)
			return s.doAntigravityRequest(upstream, TraceUsageConnection(observers[0], req), proxyURL, account)
		})
	}
	if browserid.Operation(req.Context()) != nil {
		if err := validateAntigravityBrowserHost(upstream, req); err != nil {
			return nil, err
		}
		return antigravityBrowserRoundTrip(req)
	}
	if account.IsTLSFingerprintEnabled() {
		return upstream.DoWithTLS(req, proxyURL, account.ID, account.Concurrency, s.tlsFPProfileService.ResolveTLSProfile(account))
	}
	return upstream.Do(req, proxyURL, account.ID, account.Concurrency)
}
