//go:build unit

package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"
	"time"

	_ "github.com/lib/pq"
	"github.com/stretchr/testify/require"
)

func TestNewAPISharedBalance(t *testing.T) {
	var reads atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/status" {
			io.WriteString(w, `{"success":true,"data":{"quota_per_unit":10,"quota_display_type":"USD"}}`)
			return
		}
		reads.Add(1)
		io.WriteString(w, newAPIQuotaFixture)
	}))
	defer srv.Close()
	repo := &upstreamBillingProbeAccountRepo{accounts: map[int64]*Account{}}
	for _, id := range []int64{1, 2, 3} {
		repo.accounts[id] = &Account{ID: id, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true,
			Credentials: map[string]any{"base_url": srv.URL, "api_key": "fixture", "upstream_billing_kind": "newapi"},
			Extra:       map[string]any{UpstreamBillingProbeEnabledExtraKey: true, balanceAlertKey: map[string]any{"enabled": true, "threshold": 10}}}
	}
	repo.accounts[3].Credentials["api_key"] = "another"
	s := newUpstreamBillingProbeTestService(repo, newAPILoopback{client: srv.Client()}, nil)
	results := s.ProbeAccounts(context.Background(), []int64{1, 2})
	for _, r := range results {
		require.Empty(t, r.Error)
		require.Equal(t, "ok", r.Snapshot.Status)
		require.True(t, r.Snapshot.BalanceLow)
		require.Equal(t, 9.0, *r.Snapshot.BalanceUSD)
		require.True(t, repo.accounts[r.AccountID].Schedulable)
	}
	require.NotEqual(t, results[0].Snapshot.BalanceShared, results[1].Snapshot.BalanceShared)
	require.EqualValues(t, 1, reads.Load())
	other, err := s.ProbeAccount(context.Background(), 3)
	require.NoError(t, err)
	require.Nil(t, other.NewAPI)
	require.False(t, other.BalanceLow)
}

func TestNewAPISharedWalletBoundaries(t *testing.T) {
	var c sharedBalanceCache
	now := time.Now()
	unlimited := true
	amount := int64(90)
	a := &NewAPIBalanceReading{WalletGroup: "wallet", WalletRemaining: &amount, KeyUnlimited: &unlimited}
	c.rememberNewAPI("site", "first", now, a, 5)
	b := &NewAPIBalanceReading{WalletGroup: "wallet", WalletRemaining: &amount, KeyRemaining: &amount}
	c.rememberNewAPI("site", "limited", now, b, 5)
	now = now.Add(2 * time.Minute)
	c.rememberNewAPI("site", "second", now, b, 5)
	obs, ok := c.newAPIObservation("site", "first", now)
	require.True(t, ok)
	require.Equal(t, amount, *obs.newAPI.WalletRemaining)
	require.Nil(t, obs.newAPI.KeyRemaining)
	require.Nil(t, obs.newAPI.KeyUnlimited)
	for _, id := range []string{"limited", "unverified"} {
		_, ok = c.newAPIObservation("site", id, now)
		require.False(t, ok)
	}
	c.forget("first")
	_, ok = c.newAPIObservation("site", "first", now)
	require.False(t, ok)
	for i := 0; i < 4100; i++ {
		c.put(fmt.Sprint(i), balanceObservation{at: now}, time.Minute)
	}
	require.Len(t, c.items, 4096)
	_, ok = c.get("4099", now.Add(time.Minute))
	require.False(t, ok)
}

func TestBalanceAlertValidationAndUsage(t *testing.T) {
	for _, bad := range []map[string]any{{"enabled": true}, {"threshold": -1, "enabled": true}, {"cooldown_minutes": 4}, {"scope": "unknown"}, {"custom_emails": []string{"invalid"}}} {
		require.Error(t, validateBalanceAlert(map[string]any{balanceAlertKey: bad}))
	}
	for _, body := range []string{
		`{"mode":"unrestricted","isValid":true,"unit":"USD","remaining":0,"subscription":{}}`,
		`{"mode":"quota_limited","isValid":true,"unit":"USD","status":"expired","quota":{"unit":"USD","remaining":0,"limit":5}}`,
		`{"mode":"unrestricted","isValid":true,"unit":"CNY","balance":0}`,
		`{"mode":"unrestricted","isValid":false,"unit":"USD","balance":0}`, `{`,
	} {
		value, _ := parseUsageBalance([]byte(body))
		require.Nil(t, value)
	}
	value, kind := parseUsageBalance([]byte(`{"mode":"unrestricted","isValid":true,"unit":"USD","balance":0}`))
	require.Equal(t, "wallet", kind)
	require.Zero(t, *value)
	value, kind = parseUsageBalance([]byte(`{"mode":"quota_limited","isValid":true,"status":"active","unit":"USD","quota":{"limit":10,"unit":"USD","remaining":1.25}}`))
	require.Equal(t, "key", kind)
	require.Equal(t, 1.25, *value)
}

func TestBalanceAlertPostgres(t *testing.T) {
	socket := os.Getenv("SUB2_GROUP_QA_SOCKET")
	if socket == "" {
		t.Skip("run ops/qa_group_usage.sh")
	}
	require.Regexp(t, `^/dev/shm/sub2-group\.[a-zA-Z0-9]{8}$`, socket)
	db, err := sql.Open("postgres", "user=group_qa dbname=postgres sslmode=disable host="+socket)
	require.NoError(t, err)
	defer db.Close()
	b, err := os.ReadFile("../../migrations/265_q_upstream_balance_alert.sql")
	require.NoError(t, err)
	for i := 0; i < 2; i++ {
		_, err = db.Exec(string(b))
		require.NoError(t, err)
	}
	threshold := 5.0
	n := balanceNotice{accountID: 1, name: "a<b", subject: "wallet", observed: time.Now(), config: balanceAlertConfig{Threshold: &threshold, Cooldown: 60, Recovery: true}}
	var messages []string
	var failure error
	deliver := func(amount float64) error {
		n.observed = n.observed.Add(time.Second)
		n.amount = amount
		return deliverBalanceNotice(context.Background(), db, n, "test@example.invalid", func(_ context.Context, _, title, body string) error {
			require.NotContains(t, body, "a<b")
			if failure == nil {
				messages = append(messages, title)
			}
			return failure
		})
	}
	require.NoError(t, deliver(9))
	failure = errors.New("fixture")
	require.Error(t, deliver(1))
	failure = nil
	require.NoError(t, deliver(0))
	n.accountID = 2
	require.NoError(t, deliver(2))
	latest := n.observed
	n.observed = latest.Add(-1500 * time.Millisecond)
	require.NoError(t, deliver(8))
	require.Len(t, messages, 1)
	n.observed = latest
	require.NoError(t, deliver(6))
	require.NoError(t, deliver(7))
	require.NoError(t, deliver(5))
	require.Equal(t, []string{"上游余额不足", "上游余额已恢复", "上游余额不足"}, messages)
}
