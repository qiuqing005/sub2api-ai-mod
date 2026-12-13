package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const NewAPIBalanceMode = "newapi"

// Fields use the upstream's native quota units. A missing wallet is not an
// empty wallet, and an unlimited key says nothing about the wallet behind it.
type NewAPIBalanceReading struct {
	KeyRemaining    *int64   `json:"key_remaining,omitempty"`
	KeyUsed         *int64   `json:"key_used,omitempty"`
	KeyUnlimited    *bool    `json:"key_unlimited,omitempty"`
	WalletRemaining *int64   `json:"wallet_remaining,omitempty"`
	WalletUsed      *int64   `json:"wallet_used,omitempty"`
	WalletGroup     string   `json:"wallet_group,omitempty"`
	QuotaPerUnit    *float64 `json:"quota_per_unit,omitempty"`
	DisplayUnit     string   `json:"display_unit,omitempty"`
}

func newAPIBalanceMode(a *Account) bool {
	return a != nil && a.GetCredential("upstream_billing_kind") == NewAPIBalanceMode
}

type NewAPIBalanceSample struct {
	ObservedAt    time.Time             `json:"observed_at"`
	Status        string                `json:"status"`
	HTTPStatus    int                   `json:"http_status,omitempty"`
	Reason        string                `json:"reason,omitempty"`
	LastSuccessAt *time.Time            `json:"last_success_at,omitempty"`
	Reading       *NewAPIBalanceReading `json:"reading,omitempty"`
}

// Never join history across key rotations or changes of the configured route.
func NewAPIBalanceBinding(a *Account) string {
	if !newAPIBalanceMode(a) {
		return ""
	}
	base := a.GetCredential("base_url")
	if a.RoutesProtocolByInbound() && a.IsAdaptiveAPIProtocol() {
		base = a.GetCNProtocolBaseURL(APIProtocolChatCompletions)
	}
	proxy := ""
	if a.ProxyID != nil {
		proxy = strconv.FormatInt(*a.ProxyID, 10)
	}
	h := sha256.Sum256([]byte(a.Platform + "\x00" + base + "\x00" + proxy + "\x00" + a.GetCredential("api_key")))
	return hex.EncodeToString(h[:])
}

func (s *UpstreamBillingProbeService) NewAPIBalanceHistory(ctx context.Context, id int64) ([]NewAPIBalanceSample, error) {
	if s == nil || s.accountRepo == nil {
		return nil, ErrUpstreamBillingProbeUnavailable
	}
	a, err := s.accountRepo.GetByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if !isUpstreamBillingProbeAccount(a) || !newAPIBalanceMode(a) {
		return nil, ErrUpstreamBillingProbeAccountInvalid
	}
	r, ok := s.accountRepo.(interface {
		ListNewAPIBalanceHistory(context.Context, int64, string) ([]NewAPIBalanceSample, error)
	})
	if !ok {
		return nil, ErrUpstreamBillingProbeUnavailable
	}
	return r.ListNewAPIBalanceHistory(ctx, id, NewAPIBalanceBinding(a))
}

func newAPISiteRoot(base string) (string, error) {
	u, err := url.Parse(base)
	if err != nil || u.Hostname() == "" || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.RawPath != "" {
		return "", errors.New("invalid site root")
	}
	u.Host = strings.ToLower(u.Host)
	u.Path = strings.TrimSuffix(strings.TrimRight(u.Path, "/"), "/v1")
	for _, part := range strings.Split(u.Path, "/") {
		if part == ".." || part == "." {
			return "", errors.New("invalid site path")
		}
	}
	return strings.TrimRight(u.String(), "/"), nil
}

func parseNewAPIBalance(site string, body []byte) (*NewAPIBalanceReading, error) {
	var envelope struct {
		Code, Success *bool
		Error         json.RawMessage
		Data          *struct {
			Object    string `json:"object"`
			Remaining *int64 `json:"total_available"`
			Used      *int64 `json:"total_used"`
			Unlimited *bool  `json:"unlimited_quota"`
			Wallet    *struct {
				Remaining *int64 `json:"total_available"`
				Used      *int64 `json:"total_used"`
				Owner     *int64 `json:"user_id"`
			} `json:"user_quota"`
		}
	}
	if json.Unmarshal(body, &envelope) != nil || (envelope.Code == nil && envelope.Success == nil) ||
		(envelope.Code != nil && !*envelope.Code) || (envelope.Success != nil && !*envelope.Success) ||
		(len(envelope.Error) != 0 && string(envelope.Error) != "null") || envelope.Data == nil || envelope.Data.Object != "token_usage" {
		return nil, errors.New("invalid token usage envelope")
	}
	d := envelope.Data
	r := &NewAPIBalanceReading{KeyUsed: d.Used, KeyUnlimited: d.Unlimited}
	if d.Unlimited == nil || !*d.Unlimited {
		r.KeyRemaining = d.Remaining
	}
	if d.Wallet != nil {
		r.WalletRemaining, r.WalletUsed = d.Wallet.Remaining, d.Wallet.Used
		// Require an identity in the authenticated wallet response, not a
		// matching email, a local account group, identical amounts or host.
		if id := d.Wallet.Owner; id != nil && *id > 0 && r.WalletRemaining != nil {
			h := sha256.Sum256([]byte("newapi\x00" + site + "\x00" + strconv.FormatInt(*id, 10)))
			r.WalletGroup = hex.EncodeToString(h[:])
		}
	}
	if r.KeyRemaining == nil && (r.KeyUnlimited == nil || !*r.KeyUnlimited) && r.WalletRemaining == nil {
		return nil, errors.New("missing quota")
	}
	for _, n := range []*int64{r.KeyRemaining, r.KeyUsed, r.WalletRemaining, r.WalletUsed} {
		if n != nil && (*n > 1<<53-1 || *n < -(1<<53-1)) {
			return nil, errors.New("quota outside display range")
		}
	}
	return r, nil
}

func applyNewAPIUnits(r *NewAPIBalanceReading, body []byte) {
	var v struct {
		Success *bool
		Error   json.RawMessage
		Data    struct {
			Ratio *float64 `json:"quota_per_unit"`
			Unit  string   `json:"quota_display_type"`
		}
	}
	if json.Unmarshal(body, &v) != nil || v.Success == nil || !*v.Success || (len(v.Error) > 0 && string(v.Error) != "null") ||
		v.Data.Ratio == nil || *v.Data.Ratio <= 0 || math.IsInf(*v.Data.Ratio, 0) || math.IsNaN(*v.Data.Ratio) {
		return
	}
	// CNY/custom displays can require additional site-specific exchange rates.
	// Preserve raw units unless this site explicitly declares USD.
	if strings.EqualFold(v.Data.Unit, "USD") {
		r.QuotaPerUnit = v.Data.Ratio
		r.DisplayUnit = "USD"
	}
}

// A bounded per-origin budget is shared by manual and periodic probes.
type newAPISiteBudget struct {
	mu   sync.Mutex
	next map[string]time.Time
}

func (b *newAPISiteBudget) take(site string, now time.Time) (time.Duration, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.next == nil {
		b.next = make(map[string]time.Time)
	}
	if until := b.next[site]; until.After(now) {
		return until.Sub(now), false
	}
	if len(b.next) >= 1024 {
		for k, t := range b.next {
			if !t.After(now) {
				delete(b.next, k)
			}
		}
		if len(b.next) >= 1024 {
			return time.Minute, false
		}
	}
	b.next[site] = now.Add(61 * time.Second)
	return 0, true
}
func (b *newAPISiteBudget) deferUntil(site string, t time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if prev, ok := b.next[site]; ok && t.After(prev) {
		b.next[site] = t
	}
}

func (s *UpstreamBillingProbeService) probeNewAPIBalance(ctx context.Context, a *Account, base, proxy, key string, interval int, now time.Time) (*UpstreamBillingProbeSnapshot, error) {
	fail := func(status int, reason string, after time.Duration) (*UpstreamBillingProbeSnapshot, error) {
		return s.persistProbeFailure(ctx, a, interval, now, status, reason, after)
	}
	site, err := newAPISiteRoot(base)
	if err != nil || upstreamBillingProbeTargetIsOfficialAPI(base) {
		return fail(0, "invalid_newapi_site", 0)
	}
	route, id := balanceKeys(a, site, proxy, key)
	if upstreamBillingProbeEnabled(a) {
		defer s.balances.lock(id)()
		now = s.currentTime().UTC()
		if sample, ok := s.balances.newAPIObservation(route, id, now); ok {
			previous := decodeUpstreamBillingProbeSnapshot(a.Extra)
			if previous != nil && previous.NewAPIMode && previous.ReceivedAt != nil && !previous.ReceivedAt.Before(sample.at) {
				return previous, nil
			}
			return s.saveNewAPIReading(ctx, a, sample.newAPI, interval, sample.at, sample.at, true)
		}
	}
	u, _ := url.Parse(site)
	if after, ok := s.newAPIBudget.take(u.Host, now); !ok {
		prev := decodeUpstreamBillingProbeSnapshot(a.Extra)
		if prev == nil || !prev.NewAPIMode {
			prev = &UpstreamBillingProbeSnapshot{Status: UpstreamBillingProbeStatusDeferred, LastAttemptAt: now}
		} else if !prev.NextProbeAt.Before(now.Add(after)) {
			return prev, nil
		}
		prev.NewAPIMode = true
		prev.NextProbeAt = now.Add(after)
		if err := s.writeSnapshot(ctx, a, prev, nil, BillingGroupInfo{}); err != nil {
			return nil, err
		}
		return prev, nil
	}
	probe, cancel := context.WithTimeout(WithHTTPUpstreamRedirectsDisabled(ctx), upstreamBillingProbeRequestTimeout)
	defer cancel()
	fetch := func(path, auth string) ([]byte, int, time.Duration, error) {
		req, err := http.NewRequestWithContext(probe, http.MethodGet, site+path, nil)
		if err != nil {
			return nil, 0, 0, err
		}
		req.Header.Set("Accept", "application/json")
		if auth != "" {
			req.Header.Set("Authorization", "Bearer "+auth)
		}
		resp, err := s.accountTestService.httpUpstream.Do(req, proxy, a.ID, max(a.Concurrency, 1))
		if err != nil || resp == nil || resp.Body == nil {
			return nil, 0, 0, errors.New("request_failed")
		}
		defer resp.Body.Close()
		after := min(retryAfter(resp.Header, now), upstreamBillingProbeMaxDelay)
		if after > 0 {
			s.newAPIBudget.deferUntil(u.Host, now.Add(after))
		}
		if resp.StatusCode != http.StatusOK {
			return nil, resp.StatusCode, after, errors.New("http_error")
		}
		b, err := io.ReadAll(io.LimitReader(resp.Body, upstreamBillingProbeMaxBodyBytes+1))
		if err != nil || len(b) > upstreamBillingProbeMaxBodyBytes {
			return nil, resp.StatusCode, after, errors.New("invalid_response")
		}
		return b, resp.StatusCode, after, nil
	}
	b, status, after, err := fetch("/api/usage/token/", key)
	if err != nil {
		s.balances.forget(id)
		return fail(status, err.Error(), after)
	}
	reading, err := parseNewAPIBalance(site, b)
	if err != nil {
		s.balances.forget(id)
		return fail(status, "invalid_response", 0)
	}
	if b, _, _, err := fetch("/api/status", ""); err == nil {
		applyNewAPIUnits(reading, b)
	}
	at := s.currentTime().UTC()
	snap, err := s.saveNewAPIReading(ctx, a, reading, interval, now, at, false)
	if err == nil && upstreamBillingProbeEnabled(a) {
		s.balances.rememberNewAPI(route, id, at, reading, interval)
	}
	return snap, err
}

func (s *UpstreamBillingProbeService) saveNewAPIReading(ctx context.Context, a *Account, reading *NewAPIBalanceReading, interval int, now, at time.Time, shared bool) (*UpstreamBillingProbeSnapshot, error) {
	snap := &UpstreamBillingProbeSnapshot{Status: UpstreamBillingProbeStatusOK, NewAPIMode: true, NewAPI: reading, ReceivedAt: probeTimePtr(at),
		FreshUntil: probeTimePtr(at.Add(2 * time.Duration(interval) * time.Minute)), LastAttemptAt: now, NextProbeAt: at.Add(nextProbeDelay(interval, 0)), HTTPStatus: http.StatusOK, BalanceShared: shared}
	if err := s.updateSnapshot(ctx, a, snap, nil, BillingGroupInfo{}); err != nil {
		return nil, err
	}
	return snap, nil
}
