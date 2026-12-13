package service

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

const newAPIQuotaFixture = `{"code":true,"data":{"object":"token_usage","unlimited_quota":false,"total_available":0,"total_used":7,"user_quota":{"total_available":90,"user_id":17}}}`

func TestNewAPIBalanceScopeAndUnits(t *testing.T) {
	a, err := parseNewAPIBalance("https://relay.example/one", []byte(newAPIQuotaFixture))
	require.NoError(t, err)
	require.Zero(t, *a.KeyRemaining)
	require.EqualValues(t, 90, *a.WalletRemaining)
	require.Len(t, a.WalletGroup, 64)
	b, err := parseNewAPIBalance("https://relay.example/two", []byte(newAPIQuotaFixture))
	require.NoError(t, err)
	require.NotEqual(t, a.WalletGroup, b.WalletGroup)
	noOwner, err := parseNewAPIBalance("https://relay.example/one", []byte(strings.Replace(newAPIQuotaFixture, `,"user_id":17`, "", 1)))
	require.NoError(t, err)
	require.Empty(t, noOwner.WalletGroup)
	unlimited, err := parseNewAPIBalance("https://relay.example", []byte(`{"success":true,"data":{"object":"token_usage","unlimited_quota":true,"total_available":0}}`))
	require.NoError(t, err)
	require.Nil(t, unlimited.KeyRemaining)
	require.Nil(t, unlimited.WalletRemaining)
	for _, body := range []string{strings.Replace(newAPIQuotaFixture, `"code":true`, `"code":false`, 1), strings.Replace(newAPIQuotaFixture, `"code":true`, `"error":{"message":"sensitive"},"code":true`, 1), `{}`, `{"code":true,"data":{"object":"token_usage"}}`, strings.Replace(newAPIQuotaFixture, `"total_used":7`, `"total_used":9007199254740993`, 1)} {
		_, err := parseNewAPIBalance("site", []byte(body))
		require.Error(t, err)
	}
	for _, body := range []string{`{}`, `{"success":true,"data":{"quota_per_unit":0,"quota_display_type":"USD"}}`, `{"success":true,"data":{"quota_per_unit":123,"quota_display_type":"CNY"}}`} {
		applyNewAPIUnits(a, []byte(body))
		require.Nil(t, a.QuotaPerUnit)
	}
	applyNewAPIUnits(a, []byte(`{"success":true,"data":{"quota_per_unit":100,"quota_display_type":"USD"}}`))
	require.Equal(t, 100.0, *a.QuotaPerUnit)
}

type newAPILoopback struct {
	HTTPUpstream
	client *http.Client
}

func (l newAPILoopback) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	if !HTTPUpstreamRedirectsDisabled(req.Context()) {
		panic("credentialed probe must not follow redirects")
	}
	return l.client.Do(req)
}

func TestNewAPIAdminProbeLoopback(t *testing.T) {
	var reads, metadata atomic.Int64
	var status atomic.Int64
	status.Store(200)
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/tenant/api/usage/token/":
			reads.Add(1)
			if r.Header.Get("Authorization") != "Bearer fixture-newapi" {
				http.Error(w, "denied", 401)
				return
			}
			w.WriteHeader(int(status.Load()))
			_, _ = io.WriteString(w, newAPIQuotaFixture)
		case "/tenant/api/status":
			metadata.Add(1)
			if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
				t.Error("public metadata received credentials")
			}
			_, _ = io.WriteString(w, `{"success":true,"data":{"quota_per_unit":10,"quota_display_type":"USD"}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer site.Close()
	rate := 3.0
	a := &Account{ID: 17, Type: AccountTypeAPIKey, Platform: PlatformOpenAI, Status: StatusActive, Schedulable: true, RateMultiplier: &rate,
		Credentials: map[string]any{"api_key": "fixture-newapi", "base_url": site.URL + "/tenant/v1", "upstream_billing_kind": "newapi"},
		Extra:       map[string]any{UpstreamBillingProbeEnabledExtraKey: true, UpstreamBillingRateSyncEnabledExtraKey: true}}
	other := *a
	other.ID = 18
	other.Extra = map[string]any{}
	repo := &upstreamBillingProbeAccountRepo{accounts: map[int64]*Account{a.ID: a, other.ID: &other}}
	s := newUpstreamBillingProbeTestService(repo, newAPILoopback{client: site.Client()}, nil)
	now := time.Now().UTC()
	s.now = func() time.Time { return now }
	first, err := s.ProbeAccount(context.Background(), 17)
	require.NoError(t, err)
	require.Equal(t, "ok", first.Status)
	require.EqualValues(t, 90, *first.NewAPI.WalletRemaining)
	require.Zero(t, *first.NewAPI.KeyRemaining)
	require.Equal(t, 10.0, *first.NewAPI.QuotaPerUnit)
	require.Nil(t, first.SyncedRateMultiplier)
	again, err := s.ProbeAccount(context.Background(), 17)
	require.NoError(t, err)
	require.Equal(t, first.ReceivedAt, again.ReceivedAt)
	deferred, err := s.ProbeAccount(context.Background(), 18)
	require.NoError(t, err)
	require.Equal(t, "deferred", deferred.Status)
	require.Nil(t, deferred.NewAPI)
	require.EqualValues(t, 1, reads.Load())
	require.EqualValues(t, 1, metadata.Load())
	now = now.Add(2 * time.Minute)
	status.Store(403)
	failed, err := s.ProbeAccount(context.Background(), 17)
	require.NoError(t, err)
	require.Equal(t, "failed", failed.Status)
	require.Equal(t, first.ReceivedAt, failed.ReceivedAt)
	require.Equal(t, first.NewAPI, failed.NewAPI)
	require.Equal(t, 403, failed.HTTPStatus)
	require.Equal(t, 3.0, *a.RateMultiplier)
	require.True(t, a.Schedulable)
	raw, err := json.Marshal(failed)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "fixture-newapi")
}
