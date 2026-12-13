//go:build unit

package service

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type claudeRecoveryCacheFixture struct {
	GatewayCache
	mu          sync.Mutex
	checkpoints map[string]*ClaudeSizeCheckpoint
	rejections  map[string]*ClaudeRequestSizeError
	claimed     map[string]bool
	fail        bool
}

func newClaudeRecoveryCache() *claudeRecoveryCacheFixture {
	return &claudeRecoveryCacheFixture{checkpoints: map[string]*ClaudeSizeCheckpoint{}, rejections: map[string]*ClaudeRequestSizeError{}, claimed: map[string]bool{}}
}
func (f *claudeRecoveryCacheFixture) GetClaudeSizeCheckpoint(_ context.Context, key string) (*ClaudeSizeCheckpoint, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail {
		return nil, errors.New("offline")
	}
	if value := f.checkpoints[key]; value != nil {
		copy := *value
		return &copy, nil
	}
	return nil, nil
}
func (f *claudeRecoveryCacheFixture) PutClaudeSizeCheckpoint(_ context.Context, key string, v *ClaudeSizeCheckpoint) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail {
		return errors.New("offline")
	}
	copy := *v
	if previous := f.checkpoints[key]; previous != nil {
		if previous.StartedAt >= v.StartedAt {
			return nil
		}
		if previous.NoticeAt > 0 && (v.StartedAt <= previous.NoticeAt || v.RequestBytes <= 0 ||
			v.RequestBytes >= previous.RejectedRequestBytes || v.PrefixHash == previous.NoticePrefixHash) {
			copy.NoticeAt = previous.NoticeAt
			copy.NoticePrefixHash = previous.NoticePrefixHash
			copy.RejectedRequestBytes = previous.RejectedRequestBytes
		}
	}
	f.checkpoints[key] = &copy
	return nil
}
func (f *claudeRecoveryCacheFixture) GetClaudeSizeRejection(_ context.Context, key string) (*ClaudeRequestSizeError, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail {
		return nil, errors.New("offline")
	}
	return f.rejections[key], nil
}
func (f *claudeRecoveryCacheFixture) PutClaudeSizeRejection(_ context.Context, key string, v *ClaudeRequestSizeError) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail {
		return errors.New("offline")
	}
	f.rejections[key] = v
	return nil
}
func (f *claudeRecoveryCacheFixture) ClaimClaudeSizeNotice(_ context.Context, scope, key string, expected *ClaudeSizeCheckpoint, rejectedBytes int64) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail {
		return false, errors.New("offline")
	}
	checkpoint := f.checkpoints[scope]
	if checkpoint == nil || checkpoint.NoticeAt > 0 || f.claimed[key] ||
		checkpoint.StartedAt != expected.StartedAt || checkpoint.PrefixHash != expected.PrefixHash {
		return false, nil
	}
	checkpoint.NoticeAt = time.Now().UnixMicro()
	checkpoint.NoticePrefixHash = checkpoint.PrefixHash
	checkpoint.RejectedRequestBytes = rejectedBytes
	f.claimed[key] = true
	return true, nil
}

type claudeRecoveryTransport struct {
	calls    int
	body     []byte
	response string
	status   int
	hook     func(*http.Request)
}

func (u *claudeRecoveryTransport) Do(r *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	u.calls++
	u.body, _ = io.ReadAll(r.Body)
	_ = r.Body.Close()
	if u.hook != nil {
		u.hook(r)
	}
	response := u.response
	if response == "" {
		response = `{"id":"msg_notice","type":"message","role":"assistant","model":"claude-sonnet-4-5","content":[{"type":"text","text":"This request could not be completed because the context is too large. Please shorten tool results before trying again."}],"stop_reason":"end_turn","usage":{"input_tokens":120,"output_tokens":32}}`
	}
	status := u.status
	if status == 0 {
		status = 200
	}
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(response))}, nil
}
func (u *claudeRecoveryTransport) DoWithTLS(r *http.Request, p string, id int64, limit int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(r, p, id, limit)
}
func claudeRecoveryContext(ctx context.Context, protocol string) *gin.Context {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/"+protocol, nil).WithContext(ctx)
	c.Request.Header.Set("session_id", "test-conversation-1")
	return c
}
func claudeRecoveryFixture() (*GatewayService, *Account, *APIKey, *claudeRecoveryCacheFixture, *claudeRecoveryTransport) {
	cache, upstream := newClaudeRecoveryCache(), &claudeRecoveryTransport{}
	svc := &GatewayService{cache: cache, httpUpstream: upstream, cfg: &config.Config{}}
	account := &Account{ID: 9, Platform: PlatformAnthropic, Type: AccountTypeAPIKey,
		Credentials: map[string]any{"api_key": "fixture-only"}, Extra: map[string]any{ClaudeSizeNoticeEnabledKey: true}}
	group := int64(3)
	key := &APIKey{ID: 4, UserID: 5, GroupID: &group}
	return svc, account, key, cache, upstream
}
func claudeRecoveryBody(protocol, extra string) []byte {
	field := "messages"
	if protocol == "responses" {
		field = "input"
	}
	return []byte(`{"model":"claude-sonnet-4-5","stream":true,"` + field + `":[{"role":"user","content":"prior accepted context"}` + extra + `]}`)
}
func seedClaudeRecovery(t *testing.T, svc *GatewayService, account *Account, key *APIKey, protocol string) {
	t.Helper()
	c := claudeRecoveryContext(context.Background(), protocol)
	_, err := svc.ForwardWithClaudeSizeRecovery(c.Request.Context(), c, key, account, claudeRecoveryBody(protocol, ""), protocol, func() (*ForwardResult, error) {
		return &ForwardResult{Model: "claude-sonnet-4-5"}, nil
	})
	require.NoError(t, err)
}

func TestClaudeSizeRecoveryNoticeAndDedup(t *testing.T) {
	for _, protocol := range []string{"responses", "messages", "chat"} {
		t.Run(protocol, func(t *testing.T) {
			svc, account, key, cache, transport := claudeRecoveryFixture()
			seedClaudeRecovery(t, svc, account, key, protocol)
			require.Len(t, cache.checkpoints, 1)
			body := claudeRecoveryBody(protocol, `,{"role":"user","content":"REJECTED_CURRENT_SECRET"}`)
			sizeErr := &ClaudeRequestSizeError{Kind: "text_bytes", UpstreamStatus: 400, TextBytesAtLeast: 40_000_000, LimitBytes: 32_000_000}
			calls, held := 0, true
			transport.hook = func(r *http.Request) {
				require.True(t, held, "notice is inside caller admission")
				_, hasDeadline := r.Context().Deadline()
				require.True(t, hasDeadline)
			}
			forward := func() (*ForwardResult, error) { calls++; return nil, sizeErr }
			c := claudeRecoveryContext(context.Background(), protocol)
			result, err := svc.ForwardWithClaudeSizeRecovery(c.Request.Context(), c, key, account, body, protocol, forward)
			held = false
			require.Nil(t, result)
			require.Same(t, sizeErr, err, "original failure is retained")
			require.Equal(t, 1, transport.calls)
			require.Contains(t, string(transport.body), "prior accepted context")
			require.NotContains(t, string(transport.body), "REJECTED_CURRENT_SECRET")
			require.False(t, gjson.GetBytes(transport.body, "tools").Exists())
			require.False(t, gjson.GetBytes(transport.body, "stream").Bool())
			notice := GetClaudeSizeNoticeResult(c)
			require.NotNil(t, notice)
			require.NotEmpty(t, notice.Text)
			require.Equal(t, 120, notice.Usage.Usage.InputTokens)
			require.True(t, strings.HasPrefix(notice.Usage.RequestID, ClaudeSizeNoticeUsagePrefix))
			require.Len(t, cache.checkpoints, 1, "notice is not a checkpoint")
			c = claudeRecoveryContext(context.Background(), protocol)
			_, err = svc.ForwardWithClaudeSizeRecovery(c.Request.Context(), c, key, account, body, protocol, forward)
			var cached *ClaudeRequestSizeError
			require.ErrorAs(t, err, &cached)
			require.True(t, cached.Cached)
			require.Equal(t, 1, calls, "known rejection is not sent again")
			require.Equal(t, 1, transport.calls)
			require.Nil(t, GetClaudeSizeNoticeResult(c))
		})
	}
}

func TestClaudeSizeRecoveryIsolationAndFailureGuards(t *testing.T) {
	for _, scenario := range []string{"disabled", "no-history", "other-user", "other-key", "other-group", "other-session", "conflict", "missing-id", "other-model", "branch", "compact", "partial", "canceled", "redis-down", "unrelated-error", "passthrough"} {
		t.Run(scenario, func(t *testing.T) {
			svc, account, key, cache, transport := claudeRecoveryFixture()
			if scenario != "no-history" {
				seedClaudeRecovery(t, svc, account, key, "responses")
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			c := claudeRecoveryContext(ctx, "responses")
			body := claudeRecoveryBody("responses", `,{"role":"user","content":"rejected"}`)
			var failure error = &ClaudeRequestSizeError{Kind: "wire_bytes", LimitBytes: 31_000_000}
			switch scenario {
			case "disabled":
				delete(account.Extra, ClaudeSizeNoticeEnabledKey)
			case "other-user":
				key.UserID++
			case "other-key":
				key.ID++
			case "other-group":
				group := int64(6)
				key.GroupID = &group
			case "other-session":
				c.Request.Header.Set("session_id", "different")
			case "conflict":
				c.Request.Header.Set("conversation_id", "different")
			case "missing-id":
				c.Request.Header.Del("session_id")
			case "other-model":
				body = []byte(strings.ReplaceAll(string(body), "claude-sonnet-4-5", "claude-opus-4-5"))
			case "branch":
				body = []byte(strings.ReplaceAll(string(body), "prior accepted context", "different history"))
			case "compact":
				c.Request.URL.Path = "/v1/responses/compact"
			case "redis-down":
				cache.fail = true
			case "unrelated-error":
				failure = errors.New("quota exhausted")
			case "passthrough":
				account.Extra["anthropic_passthrough"] = true
			}
			_, err := svc.ForwardWithClaudeSizeRecovery(ctx, c, key, account, body, "responses", func() (*ForwardResult, error) {
				if scenario == "partial" {
					_, _ = c.Writer.WriteString("semantic output")
				}
				if scenario == "canceled" {
					cancel()
				}
				return nil, failure
			})
			require.Same(t, failure, err)
			require.Zero(t, transport.calls)
			require.Nil(t, GetClaudeSizeNoticeResult(c))
		})
	}
}

func TestClaudeSizeRecoveryOnlyRearmsAfterReducedSuccess(t *testing.T) {
	for _, protocol := range []string{"responses", "messages", "chat"} {
		t.Run(protocol, func(t *testing.T) {
			svc, account, key, cache, transport := claudeRecoveryFixture()
			seedClaudeRecovery(t, svc, account, key, protocol)
			original := &ClaudeRequestSizeError{Kind: "context", UpstreamStatus: 400}
			reject := func(body []byte) *ClaudeSizeNoticeResult {
				c := claudeRecoveryContext(context.Background(), protocol)
				_, err := svc.ForwardWithClaudeSizeRecovery(c.Request.Context(), c, key, account, body, protocol,
					func() (*ForwardResult, error) { return nil, original })
				require.Error(t, err)
				return GetClaudeSizeNoticeResult(c)
			}
			oversized := claudeRecoveryBody(protocol, `,{"role":"user","content":"`+strings.Repeat("oversized ", 300)+`"}`)
			require.NotNil(t, reject(oversized))
			require.Contains(t, gjson.GetBytes(transport.body, "system").String(), "automatically compact")
			changed := claudeRecoveryBody(protocol, `,{"role":"user","content":"`+strings.Repeat("changed ", 300)+`"}`)
			require.Nil(t, reject(changed))
			seedClaudeRecovery(t, svc, account, key, protocol)
			require.Nil(t, reject(claudeRecoveryBody(protocol, `,{"role":"user","content":"still oversized"}`)),
				"a successful replay of the previous input must not rearm recovery")
			require.Equal(t, 1, transport.calls)
			field := "messages"
			if protocol == "responses" {
				field = "input"
			}
			compacted := []byte(`{"model":"claude-sonnet-4-5","stream":true,"` + field + `":[{"role":"user","content":"summary"}]}`)
			// Windows may return one wall-clock sample for several fixture calls.
			// A real compacted request starts strictly after the prior completion.
			for _, checkpoint := range cache.checkpoints {
				require.Eventually(t, func() bool {
					now := time.Now().UnixMicro()
					return now > checkpoint.StartedAt && now > checkpoint.NoticeAt
				}, time.Second, time.Millisecond)
			}
			c := claudeRecoveryContext(context.Background(), protocol)
			_, err := svc.ForwardWithClaudeSizeRecovery(c.Request.Context(), c, key, account, compacted, protocol,
				func() (*ForwardResult, error) { return &ForwardResult{Model: "claude-sonnet-4-5"}, nil })
			require.NoError(t, err)
			require.Equal(t, 1, transport.calls)
			for _, checkpoint := range cache.checkpoints {
				require.Zero(t, checkpoint.NoticeAt, "reduced success must rearm the checkpoint")
				expectedHash, _ := claudeSizeHistoryHash(compacted, protocol, 0)
				require.Equal(t, expectedHash, checkpoint.PrefixHash)
			}
			next := []byte(strings.TrimSuffix(string(compacted), "]}") + `,{"role":"user","content":"next oversized request"}]}`)
			require.NotNil(t, reject(next))
			require.Equal(t, 2, transport.calls, "only a new failure after reduced success may create another notice")
		})
	}
}

func TestClaudeSizeRecoveryFailedReductionKeepsNoticeConsumed(t *testing.T) {
	for _, scenario := range []string{"forward-error", "disconnect", "http-error", "nil-result", "notice-failed"} {
		t.Run(scenario, func(t *testing.T) {
			svc, account, key, cache, transport := claudeRecoveryFixture()
			seedClaudeRecovery(t, svc, account, key, "responses")
			if scenario == "notice-failed" {
				transport.status = 429
			}
			c := claudeRecoveryContext(context.Background(), "responses")
			_, err := svc.ForwardWithClaudeSizeRecovery(c.Request.Context(), c, key, account,
				claudeRecoveryBody("responses", `,{"role":"user","content":"oversized"}`), "responses",
				func() (*ForwardResult, error) { return nil, &ClaudeRequestSizeError{Kind: "context"} })
			require.Error(t, err)
			c = claudeRecoveryContext(context.Background(), "responses")
			_, _ = svc.ForwardWithClaudeSizeRecovery(c.Request.Context(), c, key, account,
				[]byte(`{"model":"claude-sonnet-4-5","input":[{"role":"user","content":"summary"}]}`), "responses",
				func() (*ForwardResult, error) {
					switch scenario {
					case "disconnect":
						return &ForwardResult{ClientDisconnect: true}, nil
					case "http-error":
						c.Status(400)
						return &ForwardResult{}, nil
					case "nil-result":
						return nil, nil
					default:
						return nil, errors.New("reduction did not finish")
					}
				})
			for _, checkpoint := range cache.checkpoints {
				require.Positive(t, checkpoint.NoticeAt)
			}
			c = claudeRecoveryContext(context.Background(), "responses")
			_, err = svc.ForwardWithClaudeSizeRecovery(c.Request.Context(), c, key, account,
				claudeRecoveryBody("responses", `,{"role":"user","content":"changed oversized"}`), "responses",
				func() (*ForwardResult, error) { return nil, &ClaudeRequestSizeError{Kind: "context"} })
			require.Error(t, err)
			require.Nil(t, GetClaudeSizeNoticeResult(c))
			require.Equal(t, 1, transport.calls)
		})
	}
}

func TestClaudeSizeRecoveryInvalidNoticeStillRecordsUsage(t *testing.T) {
	svc, account, key, _, transport := claudeRecoveryFixture()
	seedClaudeRecovery(t, svc, account, key, "responses")
	transport.response = `{"type":"message","role":"assistant","content":[{"type":"tool_use","id":"t","name":"write","input":{}}],"stop_reason":"tool_use","usage":{"input_tokens":50,"output_tokens":20}}`
	c := claudeRecoveryContext(context.Background(), "responses")
	_, err := svc.ForwardWithClaudeSizeRecovery(c.Request.Context(), c, key, account, claudeRecoveryBody("responses", `,{"role":"user","content":"large"}`), "responses", func() (*ForwardResult, error) {
		return nil, &ClaudeRequestSizeError{Kind: "context", UpstreamStatus: 400}
	})
	require.Error(t, err)
	notice := GetClaudeSizeNoticeResult(c)
	require.NotNil(t, notice)
	require.Empty(t, notice.Text)
	require.Equal(t, 50, notice.Usage.Usage.InputTokens)
}

func TestClaudeSizeRecoveryRejectionScopeAndAcceptedInput(t *testing.T) {
	svc, account, key, cache, _ := claudeRecoveryFixture()
	seedClaudeRecovery(t, svc, account, key, "responses")
	c := claudeRecoveryContext(context.Background(), "responses")
	body := claudeRecoveryBody("responses", "")
	scope := claudeSizeScope(c, key, account, "responses", "claude-sonnet-4-5")
	old := claudeSizeRejectionKey(scope, account, body, c.Request.Header)
	account.UpdatedAt = time.Now()
	require.NotEqual(t, old, claudeSizeRejectionKey(scope, account, body, c.Request.Header))
	old = claudeSizeRejectionKey(scope, account, body, c.Request.Header)
	c.Request.Header.Set("anthropic-beta", "context-1m-2025-08-07")
	require.NotEqual(t, old, claudeSizeRejectionKey(scope, account, body, c.Request.Header), "a changed context capability must invalidate old rejections")
	require.True(t, claudeSizeCheckpointMatches(cache.checkpoints[scope], body, "responses"))
	for _, protocol := range []string{"responses", "messages", "chat"} {
		b := claudeRecoveryBody(protocol, "")
		h, n := claudeSizeHistoryHash(b, protocol, 0)
		require.NotEmpty(t, h)
		require.Equal(t, 1, n)
		p := &ClaudeSizeCheckpoint{PrefixHash: h, Count: n, Excerpt: "safe"}
		require.True(t, claudeSizeCheckpointMatches(p, claudeRecoveryBody(protocol, `,{"role":"user","content":"next"}`), protocol))
		require.False(t, claudeSizeCheckpointMatches(p, []byte(`{"input":[],"messages":[]}`), protocol))
	}
}

func TestClaudeSizeRecoveryDoesNotReusePreCompressionPolicyRejection(t *testing.T) {
	svc, account, key, cache, transport := claudeRecoveryFixture()
	seedClaudeRecovery(t, svc, account, key, "responses")
	c := claudeRecoveryContext(context.Background(), "responses")
	body := claudeRecoveryBody("responses", `,{"role":"user","content":"compressible input"}`)
	scope := claudeSizeScope(c, key, account, "responses", "claude-sonnet-4-5")
	legacyConfig, err := json.Marshal([]any{scope, account.ID, account.UpdatedAt.UnixMicro(),
		account.GetBaseURL(), account.GetCustomBaseURL(), claudeSizeHash(body),
		c.Request.Header.Values("anthropic-beta"), c.Request.Header.Values("anthropic-version")})
	require.NoError(t, err)
	cache.rejections[claudeSizeHash(legacyConfig)] = &ClaudeRequestSizeError{
		Kind: "wire_bytes", RawBytes: 36_536_880, WireBytesAtLeast: 31_000_001, LimitBytes: 31_000_000,
	}
	called := false
	_, err = svc.ForwardWithClaudeSizeRecovery(c.Request.Context(), c, key, account, body, "responses", func() (*ForwardResult, error) {
		called = true
		return &ForwardResult{Model: "claude-sonnet-4-5"}, nil
	})
	require.NoError(t, err)
	require.True(t, called, "an old compression policy rejection must not bypass the corrected compressor")
	require.Zero(t, transport.calls, "accepted original input does not need a recovery notice")
	require.Len(t, cache.checkpoints, 1, "existing session checkpoints are not discarded")
}

func TestClaudeSizeRecoveryParallelNoticeOwnership(t *testing.T) {
	svc, account, key, _, transport := claudeRecoveryFixture()
	seedClaudeRecovery(t, svc, account, key, "responses")
	const workers = 24
	var ready, done sync.WaitGroup
	ready.Add(workers)
	done.Add(workers)
	body := claudeRecoveryBody("responses", `,{"role":"user","content":"oversized"}`)
	for i := 0; i < workers; i++ {
		go func() {
			defer done.Done()
			c := claudeRecoveryContext(context.Background(), "responses")
			_, err := svc.ForwardWithClaudeSizeRecovery(c.Request.Context(), c, key, account, body, "responses", func() (*ForwardResult, error) {
				ready.Done()
				ready.Wait()
				return nil, &ClaudeRequestSizeError{Kind: "context", UpstreamStatus: 400}
			})
			if err == nil {
				t.Error("rejected original request lost its error")
			}
		}()
	}
	done.Wait()
	require.Equal(t, 1, transport.calls, "parallel rejections share one notice claim")
	c := claudeRecoveryContext(context.Background(), "responses")
	called := false
	_, err := svc.ForwardWithClaudeSizeRecovery(c.Request.Context(), c, key, account, claudeRecoveryBody("responses", ",{\"role\":\"user\",\"content\":\"shortened\"}"), "responses", func() (*ForwardResult, error) { called = true; return &ForwardResult{Model: "claude-sonnet-4-5"}, nil })
	require.NoError(t, err)
	require.True(t, called, "a shortened request is never rejected by the old fingerprint")
}

func TestClaudeSizeRecoveryDoesNotCheckpointIncompleteResponse(t *testing.T) {
	for _, scenario := range []string{"error", "disconnect", "http-error", "nil-result"} {
		t.Run(scenario, func(t *testing.T) {
			svc, account, key, cache, _ := claudeRecoveryFixture()
			c := claudeRecoveryContext(context.Background(), "responses")
			_, _ = svc.ForwardWithClaudeSizeRecovery(c.Request.Context(), c, key, account, claudeRecoveryBody("responses", ""), "responses", func() (*ForwardResult, error) {
				r := &ForwardResult{}
				switch scenario {
				case "error":
					return r, errors.New("incomplete stream")
				case "disconnect":
					r.ClientDisconnect = true
				case "http-error":
					c.Status(400)
				case "nil-result":
					return nil, nil
				}
				return r, nil
			})
			require.Empty(t, cache.checkpoints)
		})
	}
}

func TestClaudeSizeRecoveryNoticeCanceledAndRejected(t *testing.T) {
	for _, scenario := range []string{"canceled", "upstream-error", "oversized-reply", "malformed"} {
		t.Run(scenario, func(t *testing.T) {
			svc, account, key, cache, transport := claudeRecoveryFixture()
			seedClaudeRecovery(t, svc, account, key, "responses")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			c := claudeRecoveryContext(ctx, "responses")
			switch scenario {
			case "canceled":
				transport.hook = func(*http.Request) { cancel() }
			case "upstream-error":
				transport.status = 429
			case "oversized-reply":
				transport.response = strings.Repeat("A", 65537)
			case "malformed":
				transport.response = "invalid"
			}
			original := &ClaudeRequestSizeError{Kind: "wire_bytes", LimitBytes: 31_000_000}
			_, err := svc.ForwardWithClaudeSizeRecovery(ctx, c, key, account, claudeRecoveryBody("responses", `,{"role":"user","content":"large"}`), "responses", func() (*ForwardResult, error) { return nil, original })
			require.Same(t, original, err)
			require.Equal(t, 1, transport.calls)
			if notice := GetClaudeSizeNoticeResult(c); notice != nil {
				require.Empty(t, notice.Text)
			}
			require.Len(t, cache.checkpoints, 1)
			require.LessOrEqual(t, c.Writer.Size(), 0, "service never writes the notice before validation")
		})
	}
}

func TestClaudeSizeRecoveryCacheHitCannotStealOriginalNoticeClaim(t *testing.T) {
	svc, account, key, cache, transport := claudeRecoveryFixture()
	seedClaudeRecovery(t, svc, account, key, "responses")
	c := claudeRecoveryContext(context.Background(), "responses")
	body := claudeRecoveryBody("responses", `,{"role":"user","content":"oversized"}`)
	scope := claudeSizeScope(c, key, account, "responses", "claude-sonnet-4-5")
	digest := claudeSizeRejectionKey(scope, account, body, c.Request.Header)
	cache.rejections[digest] = &ClaudeRequestSizeError{Kind: "context", UpstreamStatus: 400}
	_, err := svc.ForwardWithClaudeSizeRecovery(c.Request.Context(), c, key, account, body, "responses", func() (*ForwardResult, error) { t.Error("must not resend cached rejection"); return nil, nil })
	require.Error(t, err)
	require.Empty(t, cache.claimed, "original in-flight request still owns the chance to claim")
	require.Zero(t, transport.calls)
}

func TestClaudeSizeRecoveryOAuthNoticeUsesExistingAuthWithoutTools(t *testing.T) {
	svc, account, key, _, transport := claudeRecoveryFixture()
	account.Type = AccountTypeOAuth
	account.Credentials = map[string]any{"access_token": "fixture-oauth-token"}
	seedClaudeRecovery(t, svc, account, key, "responses")
	transport.hook = func(r *http.Request) {
		require.Equal(t, "Bearer fixture-oauth-token", getHeaderRaw(r.Header, "authorization"))
	}
	c := claudeRecoveryContext(context.Background(), "responses")
	original := &ClaudeRequestSizeError{Kind: "context", UpstreamStatus: 400}
	_, err := svc.ForwardWithClaudeSizeRecovery(c.Request.Context(), c, key, account, claudeRecoveryBody("responses", `,{"role":"user","content":"oversized"}`), "responses", func() (*ForwardResult, error) { return nil, original })
	require.Same(t, original, err)
	require.Equal(t, 1, transport.calls)
	notice := GetClaudeSizeNoticeResult(c)
	require.NotNil(t, notice)
	require.NotEmpty(t, notice.Text)
	tlsBody := gjson.ParseBytes(transport.body)
	require.True(t, tlsBody.Get("tools").IsArray())
	require.Empty(t, tlsBody.Get("tools").Array(), "normalization's empty tools array grants no capability")
	require.False(t, tlsBody.Get("tool_choice").Exists())
	require.False(t, tlsBody.Get("context_management").Exists())
	require.False(t, tlsBody.Get("stream").Bool())
	require.LessOrEqual(t, len(transport.body), 65536)
}
