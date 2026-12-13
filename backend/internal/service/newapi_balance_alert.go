package service

import (
	"encoding/hex"
	"math"
	"time"
)

const (
	OpsNewAPIKeyUSD    = "newapi_key_remaining_usd"
	OpsNewAPIWalletUSD = "newapi_wallet_remaining_usd"
)

type NewAPIBalancePoint struct {
	Subject   string
	AccountID int64
	Platform  string
	At, Until time.Time
	USD       *float64
}

// Unknown observations suppress older conflicting observations but never
// recover an open alert. No credential, URL or wallet owner is displayed.
func NewAPIAlertPoint(metric, binding string, accountID int64, platform string, s *UpstreamBillingProbeSnapshot, now time.Time) (NewAPIBalancePoint, bool) {
	var p NewAPIBalancePoint
	if s == nil || !s.NewAPIMode || s.LastAttemptAt.IsZero() || s.LastAttemptAt.After(now) {
		return p, false
	}
	p.AccountID, p.Platform, p.At = accountID, platform, s.LastAttemptAt
	key, prefix := binding, "key:"
	r := s.NewAPI
	if metric == OpsNewAPIWalletUSD {
		if r == nil {
			return p, false
		}
		key, prefix = r.WalletGroup, "wallet:"
	} else if metric != OpsNewAPIKeyUSD {
		return p, false
	}
	if len(key) != 64 {
		return p, false
	}
	if _, err := hex.DecodeString(key); err != nil {
		return p, false
	}
	p.Subject = prefix + key
	if r == nil || s.Status != UpstreamBillingProbeStatusOK || s.HTTPStatus != 200 || s.ReceivedAt == nil ||
		s.ReceivedAt.Before(p.At) || s.ReceivedAt.After(now) || s.FreshUntil == nil || !s.FreshUntil.After(now) {
		return p, true
	}
	p.At, p.Until = *s.ReceivedAt, *s.FreshUntil
	if r.DisplayUnit != "USD" || r.QuotaPerUnit == nil || !(*r.QuotaPerUnit > 0) || math.IsInf(*r.QuotaPerUnit, 0) {
		return p, true
	}
	var remaining *int64
	if metric == OpsNewAPIWalletUSD {
		remaining = r.WalletRemaining
	} else if r.KeyUnlimited != nil && !*r.KeyUnlimited {
		remaining = r.KeyRemaining
	}
	if remaining != nil {
		value := float64(*remaining) / *r.QuotaPerUnit
		if !math.IsNaN(value) && !math.IsInf(value, 0) {
			p.USD = &value
		}
	}
	return p, true
}

func MergeNewAPIAlertPoint(points map[string]NewAPIBalancePoint, p NewAPIBalancePoint) {
	prev, found := points[p.Subject]
	switch {
	case !found || p.At.After(prev.At):
		points[p.Subject] = p
	case p.At.Equal(prev.At):
		// Equal timestamps with different balances give no safe ordering.
		if p.USD == nil || prev.USD == nil || *p.USD != *prev.USD {
			prev.USD = nil
		}
		if p.AccountID < prev.AccountID {
			prev.AccountID, prev.Platform = p.AccountID, p.Platform
		}
		if p.Until.Before(prev.Until) {
			prev.Until = p.Until
		}
		points[p.Subject] = prev
	}
}
