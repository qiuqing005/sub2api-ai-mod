//go:build unit

package service

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/model"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestBrowserVersionRestoreFencesAndPrivacy(t *testing.T) {
	ctx := WithBrowserIdentityEdit(context.Background())
	a := browserTestInput()
	a.ID = 7
	a.Extra = map[string]any{"browser_id_mode": "auto", identityHistoryKey: "injected"}
	require.NoError(t, NormalizeBrowserIdentityRecord(ctx, nil, a))
	require.Empty(t, browserHistory(a))
	original := browserVersion(a)
	edited := cloneBrowserTestAccount(a)
	edited.Extra["browser_id_lang"] = "zh-CN"
	edited.Extra["browser_id_mode"] = "custom"
	edited.Extra["browser_id_template"] = "ff120-win10"
	edited.Extra[identityHistoryKey] = []any{"invalid"}
	require.NoError(t, NormalizeBrowserIdentityRecord(ctx, a, edited))
	require.Len(t, browserHistory(edited), 1)
	s, store := newBrowserTestService(t)
	store.accounts[a.ID] = edited
	result, err := s.IdentityHealth(ctx, a.ID)
	require.NoError(t, err)
	require.Equal(t, "active", result.Browser.State)
	require.True(t, result.History[0].Restorable)
	raw, err := json.Marshal(result)
	require.NoError(t, err)
	for _, key := range []string{"test-access", "test-refresh", "stable-subject", "browser_id_seed", a.GetExtraString("browser_id_seed"), edited.GetExtraString("browser_id_seed")} {
		require.NotContains(t, string(raw), key)
	}
	require.Error(t, RestoreBrowserIdentityRecord(ctx, edited, 1, 1))
	require.Error(t, RestoreBrowserIdentityRecord(ctx, edited, 9, 2))
	require.NoError(t, RestoreBrowserIdentityRecord(ctx, edited, 1, 2))
	require.Equal(t, original.Template, browserVersion(edited).Template)
	require.Equal(t, original.Mode, browserVersion(edited).Mode)
	require.Equal(t, original.Language, browserVersion(edited).Language)
	require.Equal(t, int64(3), browserVersion(edited).Generation)
	require.NotEqual(t, a.GetExtraString("browser_id_seed"), edited.GetExtraString("browser_id_seed"))
	require.Equal(t, a.Credentials, edited.Credentials)
	require.Error(t, RestoreBrowserIdentityRecord(ctx, edited, 1, 2))
	for i := 0; i < 12; i++ {
		require.NoError(t, ResetBrowserIdentityRecord(ctx, edited))
	}
	require.Len(t, browserHistory(edited), identityHistoryLimit)
	rebound := cloneBrowserTestAccount(edited)
	rebound.Credentials["chatgpt_account_id"] = "new-subject"
	require.NoError(t, NormalizeBrowserIdentityRecord(ctx, edited, rebound))
	require.Empty(t, browserHistory(rebound))
}

func TestBrowserHistoryOffRebind(t *testing.T) {
	ctx := WithBrowserIdentityEdit(t.Context())
	a := browserTestInput()
	a.Credentials = map[string]any{"access_token": "previous"}
	a.Extra = map[string]any{"browser_id_mode": "auto"}
	require.NoError(t, NormalizeBrowserIdentityRecord(ctx, nil, a))
	off := cloneBrowserTestAccount(a)
	off.Extra["browser_id_mode"] = "off"
	require.NoError(t, NormalizeBrowserIdentityRecord(ctx, a, off))
	require.Len(t, browserHistory(off), 1)
	rebound := cloneBrowserTestAccount(off)
	rebound.Credentials = map[string]any{"access_token": "replacement"}
	require.NoError(t, NormalizeBrowserIdentityRecord(ctx, off, rebound))
	require.Empty(t, browserHistory(rebound))
	require.Empty(t, rebound.GetExtraString("browser_id_seed"))
	require.Equal(t, int64(3), browserNumber(rebound.Extra, "browser_id_gen"))
	require.Error(t, RestoreBrowserIdentityRecord(ctx, rebound, 1, 2))
	require.Error(t, RestoreBrowserIdentityRecord(ctx, rebound, 1, 3))
}

func TestBrowserHealthFlagsAndTLSOwnership(t *testing.T) {
	ctx := context.Background()
	s, _ := newBrowserTestService(t)
	a := browserTestInput()
	a.ID = 34
	a.Extra = map[string]any{"browser_id_mode": "auto", "enable_tls_fingerprint": true, "tls_fingerprint_profile_id": int64(100)}
	require.NoError(t, NormalizeBrowserIdentityRecord(ctx, nil, a))
	s.profiles = &TLSFingerprintProfileService{localCache: map[int64]*model.TLSFingerprintProfile{}}
	a.Extra["tls_fingerprint_profile_id"] = int64(0)
	require.Equal(t, "unbound", s.tlsHealthState(a))
	a.Extra["tls_fingerprint_profile_id"] = int64(100)
	require.Equal(t, "missing", s.tlsHealthState(a))
	owner := int64(22)
	s.profiles.localCache[100] = &model.TLSFingerprintProfile{OwnerAccountID: &owner}
	require.Equal(t, "wrong_owner", s.tlsHealthState(a))
	owner = 34
	require.Equal(t, "active", s.tlsHealthState(a))
	require.Equal(t, "global_off", browserHealthState(a, false))
	a.Extra["browser_id_revision"] = 42
	require.Equal(t, "fallback", browserHealthState(a, true))
	a.Extra["browser_id_subject_hash"] = "wrong"
	require.Equal(t, "invalid", browserHealthState(a, true))
	a.Extra["browser_id_handover_status"] = "pending"
	require.Equal(t, "pending", browserHealthState(a, true))
}

func TestAntigravitySessionObservationWindow(t *testing.T) {
	var s sessionObservations
	now := time.Now()
	require.Equal(t, "missing_key", s.record(1, 0, "", true, now))
	require.Equal(t, "missing_session", s.record(1, 5, "", false, now))
	require.Equal(t, "new", s.record(1, 5, "-123", true, now))
	require.Equal(t, "reused", s.record(1, 5, "-123", true, now))
	require.Equal(t, "new", s.record(2, 5, "-123", true, now))
	require.Equal(t, "new", s.record(1, 5, "-123", true, now.Add(30*time.Minute)))
	require.Equal(t, AntigravitySessionStats{Attempts: 5, Reused: 1, NewSessions: 2, MissingKey: 1, MissingSession: 1}, s.snapshot(1))
	for i := 0; i < 160; i++ {
		s.record(1, 5, fmt.Sprint(i), true, now)
	}
	require.Len(t, s.accounts[1].seen, 128)
}

func TestUsageIdentityPrivacyAndRetryReplacement(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	req := httptest.NewRequest(http.MethodPost, "/v1/responses/compact?private=value", nil)
	req.Header.Set("Content-Encoding", "zstd")
	req.Header.Set("Authorization", "secret")
	observeUsageIdentity(c, browserTestInput(), req, "standard", "")
	require.Equal(t, "compact", snapshotUsageIdentity(c).Transport)
	require.Equal(t, "zstd", snapshotUsageIdentity(c).Compression)
	req.URL.Path = "/v1/responses"
	req.Header.Set("Content-Encoding", "untrusted")
	observeUsageIdentity(c, antigravityIdentityAccount(), req, "browser", "new")
	require.Equal(t, &UsageIdentityObservation{Profile: "browser", Transport: "http", Session: "new"}, snapshotUsageIdentity(c))
}

func TestAntigravitySessionCountsDispatches(t *testing.T) {
	account := antigravityIdentityAccount()
	account.ID = 66723
	c, _ := newAntigravityCompatContext(http.MethodPost, "/v1/messages", nil)
	c.Set("api_key", &APIKey{ID: 81})
	stageAntigravityRequestIdentity(c, account, []byte(`{"metadata":{"session_id":"project-private"}}`))
	s := &AntigravityGatewayService{}
	before := antigravitySessions.snapshot(account.ID)
	build := func() *http.Request {
		r, err := s.newAntigravityAPIRequest(t.Context(), c, account, "https://example.invalid",
			"streamGenerateContent", "token", []byte(`{"project":"p","request":{"contents":[]}}`))
		require.NoError(t, err)
		return r
	}
	req := build()
	require.Equal(t, before, antigravitySessions.snapshot(account.ID))
	observeAntigravityUsage(c, account, req)
	observeAntigravityUsage(c, account, build())
	require.Equal(t, "reused", snapshotUsageIdentity(c).Session)
	c.Set("api_key", &APIKey{ID: 82})
	observeAntigravityUsage(c, account, build())
	require.Equal(t, "new", snapshotUsageIdentity(c).Session)
	got := antigravitySessions.snapshot(account.ID)
	require.EqualValues(t, 3, got.Attempts-before.Attempts)
	require.EqualValues(t, 2, got.NewSessions-before.NewSessions)
	require.EqualValues(t, 1, got.Reused-before.Reused)
}

func antigravityToolBody(size int) []byte {
	return []byte(` {"project":"test","request":{"metadata":{"retained":"&<>","user_id":"old"},"sessionId":"old","contents":[{"parts":[{"functionResponse":{"response":{"n":9007199254740993,"output":"` + strings.Repeat("x", size) + `\\\"<测试>"}},"thoughtSignature":"signed"}]}],"tools":[{"x":"ok"}]}} `)
}

func TestAntigravityBorrowedEnvelope(t *testing.T) {
	for _, b := range [][]byte{antigravityToolBody(128 << 10), []byte(`{"request":{"metadata":null,"sessionId":"1","sessionId":"2"}}`), []byte(`{"reque\u0073t":{"contents":[]}}`), []byte(`{"request":null}`), []byte(`{"request":`)} {
		input := bytes.Clone(b)
		for _, opts := range []antigravityIdentityOptions{{reuse: true}, {clean: true}, {clean: true, reuse: true}} {
			actual, err := normalizeAntigravityEnvelope(b, opts, "-1", true)
			original, referr := normalizeAntigravityEnvelope(b, opts, "-1", false)
			require.Equal(t, referr, err)
			require.Equal(t, original, actual)
			require.Equal(t, input, b)
		}
	}
	body := antigravityToolBody(1 << 20)
	env, ok := borrowedEnvelopeFields(body)
	require.True(t, ok)
	r, ok := borrowedEnvelopeFields(env["request"])
	require.True(t, ok)
	require.True(t, bytes.Contains(r["contents"], []byte("9007199254740993")))
}

func BenchmarkAntigravityToolEnvelope(b *testing.B) {
	body := antigravityToolBody(8 << 20)
	for _, borrow := range []bool{false, true} {
		b.Run(fmt.Sprintf("borrow=%v", borrow), func(b *testing.B) {
			opts := antigravityIdentityOptions{clean: true, reuse: true}
			b.ReportAllocs()
			b.SetBytes(int64(len(body)))
			for b.Loop() {
				if _, err := normalizeAntigravityEnvelope(body, opts, "-1", borrow); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
