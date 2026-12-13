package service

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"log/slog"
	"math"
	"net/http"
	"net/mail"
	"strings"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/google/uuid"
)

const balanceAlertKey = "upstream_balance_alert"

type balanceAlertConfig struct {
	Enabled   bool     `json:"enabled"`
	Threshold *float64 `json:"threshold"`
	Cooldown  int      `json:"cooldown_minutes"`
	Recovery  bool     `json:"notify_recovery"`
	Scope     string   `json:"scope"`
	Emails    []string `json:"custom_emails"`
}

func readBalanceAlert(extra map[string]any) (balanceAlertConfig, error) {
	c := balanceAlertConfig{Cooldown: 60, Scope: "auto"}
	v, ok := extra[balanceAlertKey]
	if !ok || v == nil {
		return c, nil
	}
	invalid := infraerrors.BadRequest("INVALID_UPSTREAM_BALANCE_ALERT", "Invalid upstream balance threshold, scope, recipients or cooldown")
	data, err := json.Marshal(v)
	if err != nil || len(data) > 2048 || json.Unmarshal(data, &c) != nil {
		return c, invalid
	}
	if c.Enabled && (c.Threshold == nil || *c.Threshold < 0 || *c.Threshold > 1e7 || math.IsNaN(*c.Threshold)) {
		return c, invalid
	}
	if c.Cooldown < 5 || c.Cooldown > 10080 || len(c.Emails) > 5 ||
		(c.Scope != "auto" && c.Scope != "wallet" && c.Scope != "key") {
		return c, invalid
	}
	for _, addr := range c.Emails {
		parsed, err := mail.ParseAddress(addr)
		if err != nil || parsed.Address != addr || len(addr) > 254 {
			return c, invalid
		}
	}
	return c, nil
}

func validateBalanceAlert(extra map[string]any) error {
	_, err := readBalanceAlert(extra)
	return err
}

type balanceNotice struct {
	accountID           int64
	name, subject, kind string
	observed, until     time.Time
	amount              float64
	config              balanceAlertConfig
}

func parseUsageBalance(body []byte) (*float64, string) {
	var v struct {
		Mode    string   `json:"mode"`
		Valid   bool     `json:"isValid"`
		Status  string   `json:"status"`
		Unit    string   `json:"unit"`
		Balance *float64 `json:"balance"`
		Quota   *struct {
			Remaining *float64 `json:"remaining"`
			Limit     float64  `json:"limit"`
			Unit      string   `json:"unit"`
		} `json:"quota"`
		Subscription json.RawMessage `json:"subscription"`
		Error        json.RawMessage `json:"error"`
	}
	if json.Unmarshal(body, &v) != nil || !v.Valid || v.Unit != "USD" || len(v.Subscription) > 0 || len(v.Error) > 0 {
		return nil, ""
	}
	switch v.Mode {
	case "quota_limited":
		if v.Quota != nil && v.Quota.Unit == "USD" && v.Quota.Limit > 0 && (v.Status == "active" || v.Status == "quota_exhausted") {
			return v.Quota.Remaining, "key"
		}
	case "unrestricted":
		return v.Balance, "wallet"
	}
	return nil, ""
}

func (s *UpstreamBillingProbeService) subBalance(ctx context.Context, a *Account, id string) (balanceObservation, bool) {
	defer s.balances.lock(id)()
	now := s.currentTime().UTC()
	if obs, ok := s.balances.get(id, now); ok {
		return obs, true
	}
	resp, err := s.fetchBillingPath(ctx, a, false, now, "/v1/usage")
	if err != nil || resp.status != http.StatusOK {
		return balanceObservation{}, false
	}
	amount, kind := parseUsageBalance(resp.body)
	if amount == nil {
		return balanceObservation{}, false
	}
	obs := balanceObservation{at: s.currentTime().UTC(), usd: amount, kind: kind}
	s.balances.put(id, obs, balanceReuseWindow)
	return obs, false
}

// Only committed, fresh, explicitly denominated readings can fire or clear a
// notice. A probe failure can contain an older last-good reading.
func (s *UpstreamBillingProbeService) prepareBalanceNotice(ctx context.Context, a *Account, snap *UpstreamBillingProbeSnapshot) *balanceNotice {
	if !upstreamBillingProbeEnabled(a) || !a.IsActive() || snap.Status != UpstreamBillingProbeStatusOK ||
		snap.HTTPStatus != http.StatusOK || snap.ReceivedAt == nil || snap.FreshUntil == nil {
		return nil
	}
	c, err := readBalanceAlert(a.Extra)
	if err != nil || !c.Enabled {
		return nil
	}
	now := s.currentTime().UTC()
	if !snap.FreshUntil.After(now) || snap.ReceivedAt.After(now) || snap.ReceivedAt.Before(snap.LastAttemptAt) {
		return nil
	}
	base, proxy, token, err := s.billingTarget(a)
	if err != nil || upstreamBillingProbeTargetIsOfficialAPI(base) {
		return nil
	}
	route, id := balanceKeys(a, base, proxy, token)
	at := *snap.ReceivedAt
	var amount *float64
	var kind string
	if snap.NewAPIMode {
		r := snap.NewAPI
		if r == nil || r.DisplayUnit != "USD" || r.QuotaPerUnit == nil || !(*r.QuotaPerUnit > 0) || math.IsInf(*r.QuotaPerUnit, 0) {
			return nil
		}
		if c.Scope != "key" && r.WalletRemaining != nil {
			value := float64(*r.WalletRemaining) / *r.QuotaPerUnit
			amount, kind = &value, "wallet"
			if r.WalletGroup != "" {
				id = balanceDigest(route, r.WalletGroup)
			}
		} else if c.Scope != "wallet" && r.KeyRemaining != nil && r.KeyUnlimited != nil && !*r.KeyUnlimited {
			value := float64(*r.KeyRemaining) / *r.QuotaPerUnit
			amount, kind = &value, "key"
		}
	} else {
		obs, shared := s.subBalance(ctx, a, id)
		amount, kind, at = obs.usd, obs.kind, obs.at
		snap.BalanceShared = shared
	}
	if amount == nil || math.IsInf(*amount, 0) || math.IsNaN(*amount) || (c.Scope != "auto" && c.Scope != kind) {
		return nil
	}
	snap.BalanceUSD, snap.BalanceKind, snap.BalanceLow = amount, kind, *amount <= *c.Threshold
	return &balanceNotice{a.ID, a.Name, balanceDigest(kind, id, *c.Threshold, c.Cooldown, c.Recovery), kind, at, *snap.FreshUntil, *amount, c}
}

func (s *UpstreamBillingProbeService) runBalanceNotifications() {
	defer s.wg.Done()
	for {
		select {
		case <-s.parentCtx.Done():
			return
		case n := <-s.balanceEvents:
			if s.db == nil || s.balanceNotify.emailService == nil || !n.until.After(s.currentTime()) {
				continue
			}
			ctx, cancel := context.WithTimeout(s.parentCtx, 30*time.Second)
			emails := n.config.Emails
			if len(emails) == 0 {
				emails = s.balanceNotify.getAccountQuotaNotifyEmails(ctx)
			}
			for _, to := range emails {
				err := deliverBalanceNotice(ctx, s.db, n, to, s.balanceNotify.emailService.SendEmail)
				if err != nil {
					slog.Warn("upstream_balance_delivery_failed", "account_id", n.accountID)
				}
			}
			cancel()
		}
	}
}

// Claim briefly before SMTP; a failed delivery must not start a cooldown.
func deliverBalanceNotice(ctx context.Context, db *sql.DB, n balanceNotice, to string,
	send func(context.Context, string, string, string) error) error {
	subject := balanceDigest(n.subject, strings.ToLower(to))
	low := n.amount <= *n.config.Threshold
	lease := uuid.NewString()
	var previouslyLow, cooling bool
	err := db.QueryRowContext(ctx, `INSERT INTO q_upstream_balance_alert(subject,observed_at,lease_id,lease_until)
		VALUES($1,$2,$3,now()+interval '2 minutes')
		ON CONFLICT(subject) DO UPDATE SET observed_at=$2,lease_id=$3,lease_until=excluded.lease_until
		WHERE (q_upstream_balance_alert.lease_until IS NULL OR q_upstream_balance_alert.lease_until < now())
		AND q_upstream_balance_alert.observed_at <= $2
		RETURNING last_low IS NOT NULL, COALESCE(last_low > now()-$4*interval '1 minute',false)`,
		subject, n.observed, lease, n.config.Cooldown).Scan(&previouslyLow, &cooling)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if (low && !cooling) || (!low && n.config.Recovery && previouslyLow) {
		title := "上游余额不足"
		if !low {
			title = "上游余额已恢复"
		}
		label := "钱包"
		if n.kind == "key" {
			label = "密钥"
		}
		body := fmt.Sprintf("<p>%s (#%d)</p><p>%s余额：$%.4f，提醒阈值：$%.4f</p>", html.EscapeString(n.name), n.accountID, label, n.amount, *n.config.Threshold)
		err = send(ctx, to, title, body)
	}
	_, writeErr := db.ExecContext(ctx, `UPDATE q_upstream_balance_alert SET lease_id=NULL, lease_until=NULL,
		last_low=CASE WHEN NOT $3 THEN last_low WHEN $4 THEN now() ELSE NULL END
		WHERE subject=$1 AND lease_id=$2`, subject, lease, err == nil && !(low && cooling), low)
	return errors.Join(err, writeErr)
}
