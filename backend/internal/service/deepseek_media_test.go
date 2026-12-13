//go:build unit

package service

import (
	"context"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type mediaFlushFailure struct{ *httptest.ResponseRecorder }

func (mediaFlushFailure) FlushError() error { return io.ErrClosedPipe }

type mediaLoopbackTransport struct {
	HTTPUpstream
	client *http.Client
}

func (u mediaLoopbackTransport) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	return u.client.Do(req)
}

func TestDeepSeekRecognitionAfterUploadDisconnect(t *testing.T) {
	for _, tool := range []DeepSeekMediaTool{DeepSeekASR, DeepSeekOCR} {
		t.Run(string(tool), func(t *testing.T) {
			uploaded, finish := make(chan struct{}), make(chan struct{})
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if _, err := io.Copy(io.Discard, r.Body); err != nil {
					return
				}
				close(uploaded)
				select {
				case <-finish:
				case <-r.Context().Done():
					return
				}
				w.Header().Set("Content-Type", "application/json")
				if tool == DeepSeekASR {
					_, _ = io.WriteString(w, `{"text":"heard","duration_ms":1500}`)
				} else {
					_, _ = io.WriteString(w, `{"page_count":2}`)
				}
			}))
			defer up.Close()
			s := newOpenAIRecordUsageServiceWithBillingRepoForTest(nil, nil, nil, nil, nil)
			s.cfg.Security.URLAllowlist.AllowInsecureHTTP = true
			s.httpUpstream = mediaLoopbackTransport{client: up.Client()}
			a := &Account{ID: 1, Platform: PlatformDeepseek, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "fixture", "base_url": up.URL}}
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			parent, disconnect := context.WithCancel(context.Background())
			defer disconnect()
			// HTTP/1 reader and writer can race after the last byte. Wait for both
			// the transport upload callback and the actual server's full read.
			written := make(chan struct{})
			parent = httptrace.WithClientTrace(parent, &httptrace.ClientTrace{WroteRequest: func(info httptrace.WroteRequestInfo) {
				if info.Err == nil {
					close(written)
				}
			}})
			c.Request = httptest.NewRequest(http.MethodPost, tool.Path(), nil).WithContext(parent)
			type outcome struct {
				result *OpenAIForwardResult
				err    error
			}
			done := make(chan outcome, 1)
			go func() {
				result, err := s.ForwardDeepSeekMedia(parent, c, a, tool, []byte("sample"), 0)
				done <- outcome{result, err}
			}()
			wait := func(ch chan struct{}) {
				t.Helper()
				select {
				case <-ch:
				case o := <-done:
					t.Fatalf("forward ended early: %v", o.err)
				case <-time.After(3 * time.Second):
					t.Fatal("fixture upload timed out")
				}
			}
			defer func() {
				select {
				case <-finish:
				default:
					close(finish)
				}
			}()
			wait(uploaded)
			wait(written)
			disconnect()
			close(finish)
			select {
			case out := <-done:
				require.ErrorIs(t, out.err, io.ErrClosedPipe)
				require.NotNil(t, out.result)
				require.Equal(t, 2, out.result.deepSeekMedia.provider)
				require.Zero(t, out.result.deepSeekMedia.customer)
				require.True(t, out.result.ClientDisconnect)
				require.Empty(t, rec.Body.Bytes())
			case <-time.After(3 * time.Second):
				t.Fatal("receipt not returned")
			}
		})
	}
}

func TestDeepSeekRecognitionCancellation(t *testing.T) {
	for _, uploaded := range []bool{false, true} {
		parent, disconnect := context.WithCancel(context.Background())
		ctx, release := recognitionUploadContext(parent, time.Second)
		if uploaded {
			httptrace.ContextClientTrace(ctx).WroteRequest(httptrace.WroteRequestInfo{})
		}
		disconnect()
		if uploaded {
			require.NoError(t, ctx.Err())
		} else {
			select {
			case <-ctx.Done():
			case <-time.After(time.Second):
				t.Fatal("upload not cancelled")
			}
		}
		release()
		require.Error(t, ctx.Err())
	}
	parent, disconnect := context.WithCancel(context.Background())
	ctx, release := recognitionUploadContext(parent, 20*time.Millisecond)
	defer release()
	httptrace.ContextClientTrace(ctx).WroteRequest(httptrace.WroteRequestInfo{})
	disconnect()
	<-ctx.Done()
	require.ErrorIs(t, ctx.Err(), context.DeadlineExceeded)
}

func TestDeepSeekMediaForwardAndSettle(t *testing.T) {
	for _, tc := range []struct {
		name                string
		tool                DeepSeekMediaTool
		body, ct            string
		length              int64
		failFlush           bool
		provider, delivered int
		err                 bool
	}{
		{"recognition rounds up", DeepSeekASR, `{"text":"a","duration_ms":1001}`, "application/json", -1, false, 2, 2, false},
		{"recognition not delivered", DeepSeekASR, `{"text":"a","duration_ms":1001}`, "application/json", -1, true, 2, 0, true},
		{"bad duration", DeepSeekASR, `{"text":"a","duration_ms":120001}`, "application/json", -1, false, 0, 0, true},
		{"ocr pages", DeepSeekOCR, `{"page_count":3,"pages":[]}`, "application/json", -1, false, 3, 3, false},
		{"ocr error envelope", DeepSeekOCR, `{"error":{"message":"private"},"page_count":2}`, "application/json", -1, false, 0, 0, true},
		{"tts", DeepSeekTTS, "fixture", "audio/mpeg", 7, false, 5, 5, false},
		{"tts interrupted", DeepSeekTTS, "fixture", "audio/mpeg", 15, false, 0, 0, true},
		{"tts flush refused", DeepSeekTTS, "fixture", "audio/mpeg", 7, true, 5, 0, true},
		{"tts HTML error", DeepSeekTTS, "bad", "text/html", -1, false, 0, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs, ledger := &openAIRecordUsageLogRepoStub{}, &openAIRecordUsageBillingRepoStub{}
			s := newOpenAIRecordUsageServiceWithBillingRepoForTest(logs, ledger, nil, nil, nil)
			up := &anthropicHTTPUpstreamRecorder{resp: &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {tc.ct}},
				Body: io.NopCloser(strings.NewReader(tc.body)), ContentLength: tc.length}}
			s.httpUpstream = up
			account := &Account{ID: 4, Platform: PlatformDeepseek, Type: AccountTypeAPIKey, Credentials: map[string]any{
				"base_url": "https://fixture.invalid/v1", "api_key": "fixture-key"}, Extra: map[string]any{"quota_limit": 100.0}}
			rec := httptest.NewRecorder()
			var w http.ResponseWriter = rec
			if tc.failFlush {
				w = mediaFlushFailure{rec}
			}
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest("POST", tc.tool.Path(), nil)
			c.Request.Header.Set("Authorization", "Bearer do-not-forward")
			result, err := s.ForwardDeepSeekMedia(c.Request.Context(), c, account, tc.tool, []byte("fixture request"), 5)
			require.Equal(t, tc.err, err != nil)
			require.NotNil(t, up.lastReq)
			require.Equal(t, "fixture.invalid", up.lastReq.URL.Host)
			require.Equal(t, tc.tool.Path(), up.lastReq.URL.Path)
			require.True(t, HTTPUpstreamRedirectsDisabled(up.lastReq.Context()))
			require.Equal(t, "Bearer fixture-key", up.lastReq.Header.Get("Authorization"))
			require.NotContains(t, rec.Body.String(), "private")
			if tc.provider == 0 {
				require.Nil(t, result)
				return
			}
			require.Equal(t, tc.provider, result.deepSeekMedia.provider)
			require.Equal(t, tc.delivered, result.deepSeekMedia.customer)
			price := 12.0
			group := &Group{ID: 1, Platform: PlatformDeepseek, RateMultiplier: 9, AudioSTTPricePerHour: &price, AudioTTSPricePerMillionChars: &price, OCRPricePer1kPages: &price}
			want, _ := tc.tool.Quote(group, tc.delivered)
			raw, _ := tc.tool.Quote(group, tc.provider)
			for _, subscription := range []bool{false, true} {
				in := &OpenAIRecordUsageInput{Result: result, Account: account, APIKey: &APIKey{ID: 2, GroupID: &group.ID, Group: group, Quota: 100}, User: &User{ID: 3}, APIKeyService: &openAIRecordUsageAPIKeyQuotaStub{}}
				if subscription {
					group.SubscriptionType = SubscriptionTypeSubscription
					in.Subscription = &UserSubscription{ID: 5}
				}
				require.NoError(t, s.RecordUsage(context.Background(), in))
				require.Equal(t, result.RequestID, ledger.lastCmd.RequestID)
				require.Equal(t, 1.0, logs.lastLog.RateMultiplier)
				require.Equal(t, &tc.provider, logs.lastLog.MediaProviderUnits)
				require.Equal(t, &tc.delivered, logs.lastLog.MediaDeliveredUnits)
				require.InDelta(t, raw, logs.lastLog.TotalCost, 1e-12)
				require.InDelta(t, want, logs.lastLog.ActualCost, 1e-12)
				require.InDelta(t, raw, ledger.lastCmd.AccountQuotaCost, 1e-12)
				require.InDelta(t, want, ledger.lastCmd.APIKeyQuotaCost, 1e-12)
				if subscription {
					require.Zero(t, ledger.lastCmd.BalanceCost)
					require.InDelta(t, want, ledger.lastCmd.SubscriptionCost, 1e-12)
				} else {
					require.Zero(t, ledger.lastCmd.SubscriptionCost)
					require.InDelta(t, want, ledger.lastCmd.BalanceCost, 1e-12)
				}
			}
		})
	}
}

func TestDeepSeekMediaPricesAndReservation(t *testing.T) {
	for _, tool := range []DeepSeekMediaTool{DeepSeekASR, DeepSeekTTS, DeepSeekOCR} {
		group := &Group{Platform: PlatformDeepseek}
		_, ok := tool.Quote(group, 1)
		require.False(t, ok)
		for _, price := range []float64{0, 3, math.NaN(), math.Inf(1), -1, 1e12} {
			group.AudioTTSPricePerMillionChars, group.AudioSTTPricePerHour, group.OCRPricePer1kPages = &price, &price, &price
			want, ok := tool.Quote(group, tool.maxUnits())
			require.Equal(t, price == 0 || price == 3, ok)
			got, priced := (inflightEstimateDeps{}).estimate(context.Background(), &APIKey{Group: group, User: &User{}}, InflightEstimateRequest{DeepSeekTool: tool, Units: tool.maxUnits()})
			require.Equal(t, ok, priced)
			require.Equal(t, want, got)
		}
	}
	require.Equal(t, 5, DeepSeekTTSCharacters("\u6d4bA\u8bd5"))
}
