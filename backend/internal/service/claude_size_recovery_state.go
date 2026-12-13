package service

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

const (
	ClaudeSizeNoticeEnabledKey = "claude_size_notice_enabled"
	ClaudeSizeCheckpointTTL    = 30 * time.Minute
	ClaudeSizeRejectionTTL     = 15 * time.Minute
	ClaudeSizeCheckpointLimit  = 16 * 1024
	claudeSizeCacheTimeout     = 50 * time.Millisecond
)

// This optional cache capability does not change existing gateway routing keys.
type ClaudeSizeRecoveryCache interface {
	GetClaudeSizeCheckpoint(context.Context, string) (*ClaudeSizeCheckpoint, error)
	PutClaudeSizeCheckpoint(context.Context, string, *ClaudeSizeCheckpoint) error
	GetClaudeSizeRejection(context.Context, string) (*ClaudeRequestSizeError, error)
	PutClaudeSizeRejection(context.Context, string, *ClaudeRequestSizeError) error
	ClaimClaudeSizeNotice(context.Context, string, string, *ClaudeSizeCheckpoint, int64) (bool, error)
}

// A checkpoint contains only bounded text from an accepted request, never tools,
// headers or a complete transcript. PrefixHash prevents reuse after a branch/edit.
type ClaudeSizeCheckpoint struct {
	PrefixHash           string `json:"prefix_hash"`
	Count                int    `json:"count"`
	Excerpt              string `json:"excerpt"`
	StartedAt            int64  `json:"started_at"`
	RequestBytes         int64  `json:"request_bytes,omitempty"`
	NoticeAt             int64  `json:"notice_at,omitempty"`
	NoticePrefixHash     string `json:"notice_prefix_hash,omitempty"`
	RejectedRequestBytes int64  `json:"rejected_request_bytes,omitempty"`
}

func claudeSizeNoticeEnabled(account *Account) bool {
	if account == nil || account.Platform != PlatformAnthropic ||
		(account.Type != AccountTypeAPIKey && !account.IsOAuth()) ||
		account.IsAnthropicAPIKeyPassthroughEnabled() {
		return false
	}
	enabled, _ := account.Extra[ClaudeSizeNoticeEnabledKey].(bool)
	return enabled
}

func claudeSizeSessionID(c *gin.Context) string {
	if c == nil || c.Request == nil {
		return ""
	}
	id := ""
	for _, name := range clientSessionIDHeaders {
		for _, raw := range c.Request.Header.Values(name) {
			if raw == "" {
				continue
			}
			value := sanitizeSessionID(raw)
			if value == "" || (id != "" && id != value) {
				return ""
			}
			id = value
		}
	}
	return id
}

func claudeSizeScope(c *gin.Context, key *APIKey, account *Account, protocol, model string) string {
	if key == nil || key.ID <= 0 || key.UserID <= 0 || account == nil || account.ID <= 0 {
		return ""
	}
	session := claudeSizeSessionID(c)
	if session == "" || !strings.HasPrefix(model, "claude-") {
		return ""
	}
	// Hash a structured tuple, not delimiter-joined client strings.
	encoded, _ := json.Marshal([]any{key.UserID, key.ID, derefGroupID(key.GroupID),
		session, account.Platform, protocol, model})
	return claudeSizeHash(encoded)
}

func claudeSizeHash(body []byte) string {
	hash := sha256.Sum256(body)
	return hex.EncodeToString(hash[:])
}

func claudeSizeRejectionKey(scope string, account *Account, body []byte, headers http.Header) string {
	// Version only rejection fingerprints, not accepted history checkpoints.
	// Pre-compression text checks and the old gzip mode must not remain cached.
	config, _ := json.Marshal([]any{"compressed-wire-v2", scope, account.ID, account.UpdatedAt.UnixMicro(),
		account.GetBaseURL(), account.GetCustomBaseURL(), claudeSizeHash(body),
		headers.Values("anthropic-beta"), headers.Values("anthropic-version")})
	return claudeSizeHash(config)
}

// Raw JSON item hashing is deliberately conservative: formatting changes can
// miss a recovery, but cannot make unrelated histories match. No large decoding.
func claudeSizeHistoryHash(body []byte, protocol string, prefixCount int) (string, int) {
	path := "messages"
	if protocol == "responses" {
		path = "input"
	} else if protocol != "messages" && protocol != "chat" {
		return "", 0
	}
	root := gjson.ParseBytes(body)
	items := root.Get(path)
	if !items.IsArray() {
		return "", 0
	}
	h := sha256.New()
	var length [8]byte
	write := func(raw string) {
		binary.LittleEndian.PutUint64(length[:], uint64(len(raw)))
		_, _ = h.Write(length[:])
		_, _ = io.WriteString(h, raw)
	}
	write(protocol)
	write(root.Get("instructions").Raw)
	write(root.Get("system").Raw)
	count := 0
	items.ForEach(func(_, item gjson.Result) bool {
		if prefixCount > 0 && count == prefixCount {
			return false
		}
		count++
		if count > 100000 {
			return false
		}
		write(item.Raw)
		return true
	})
	if count == 0 || count > 100000 || (prefixCount > 0 && count != prefixCount) {
		return "", 0
	}
	return hex.EncodeToString(h.Sum(nil)), count
}

func claudeSizeCheckpointMatches(checkpoint *ClaudeSizeCheckpoint, body []byte, protocol string) bool {
	if checkpoint == nil || checkpoint.Count <= 0 || checkpoint.Excerpt == "" ||
		len(checkpoint.Excerpt) > 8192 || len(checkpoint.PrefixHash) != 64 {
		return false
	}
	hash, count := claudeSizeHistoryHash(body, protocol, checkpoint.Count)
	return count == checkpoint.Count && hash == checkpoint.PrefixHash
}
