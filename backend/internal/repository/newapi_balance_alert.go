package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

func newAPIBalancePoints(ctx context.Context, tx *sql.Tx, metric string, now time.Time, platform string, group *int64) (map[string]service.NewAPIBalancePoint, error) {
	rows, err := tx.QueryContext(ctx, `SELECT a.id,a.platform,a.credentials,a.proxy_id,a.extra->'upstream_billing_probe',
		h.binding,h.observed_at,h.status,h.http_status,h.reading
		FROM accounts a JOIN LATERAL (
			SELECT binding,observed_at,status,http_status,reading FROM q_newapi_balance_history
			WHERE account_id=a.id ORDER BY observed_at DESC LIMIT 1
		) h ON true WHERE a.deleted_at IS NULL AND a.type='apikey' AND a.credentials->>'upstream_billing_kind'='newapi'
		AND a.extra @> '{"upstream_billing_probe_enabled":true}' AND jsonb_typeof(a.extra->'upstream_billing_probe')='object'
		AND ($1='' OR a.platform=$1) AND ($2::bigint IS NULL OR EXISTS (
			SELECT 1 FROM account_groups g WHERE g.account_id=a.id AND g.group_id=$2))`, platform, group)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]service.NewAPIBalancePoint)
	for rows.Next() {
		a := service.Account{Type: service.AccountTypeAPIKey}
		var creds, raw, reading []byte
		var binding, status string
		var attempt time.Time
		var httpStatus int
		if err := rows.Scan(&a.ID, &a.Platform, &creds, &a.ProxyID, &raw, &binding, &attempt, &status, &httpStatus, &reading); err != nil {
			return nil, err
		}
		var snap service.UpstreamBillingProbeSnapshot
		if json.Unmarshal(creds, &a.Credentials) != nil || binding != service.NewAPIBalanceBinding(&a) ||
			json.Unmarshal(raw, &snap) != nil || snap.LastAttemptAt.Sub(attempt).Abs() >= time.Microsecond ||
			snap.Status != status || snap.HTTPStatus != httpStatus {
			continue
		}
		if status == service.UpstreamBillingProbeStatusOK {
			// Only the transactional history row certifies the quota amount.
			snap.NewAPI = nil
			if json.Unmarshal(reading, &snap.NewAPI) != nil {
				continue
			}
		}
		if p, ok := service.NewAPIAlertPoint(metric, binding, a.ID, a.Platform, &snap, now); ok {
			p.At = p.At.Round(time.Microsecond)
			service.MergeNewAPIAlertPoint(out, p)
		}
	}
	return out, rows.Err()
}

// Serializing one rule with its state and events keeps election changes (or
// disabled Redis locking) from producing two committed notification jobs.
func (r *opsRepository) EvaluateNewAPIBalanceRule(ctx context.Context, rule *service.OpsAlertRule, now time.Time, platform string, group *int64, region *string) ([]*service.OpsAlertEvent, int, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, 0, err
	}
	defer tx.Rollback()
	var version time.Time
	err = tx.QueryRowContext(ctx, `SELECT updated_at FROM ops_alert_rules WHERE id=$1 AND enabled AND metric_type=$2 FOR UPDATE`, rule.ID, rule.MetricType).Scan(&version)
	if err == sql.ErrNoRows || (err == nil && !version.Equal(rule.UpdatedAt)) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	points, err := newAPIBalancePoints(ctx, tx, rule.MetricType, now, platform, group)
	if err != nil {
		return nil, 0, err
	}
	events := make([]*service.OpsAlertEvent, 0)
	resolved := 0
	for _, p := range points {
		var at time.Time
		var until, since, fired *time.Time
		var id *int64
		err := tx.QueryRowContext(ctx, `SELECT observed_at,fresh_until,low_since,last_fired,event_id FROM q_newapi_alert_subjects
			WHERE rule_id=$1 AND subject=$2`, rule.ID, p.Subject).Scan(&at, &until, &since, &fired, &id)
		if err != nil && err != sql.ErrNoRows {
			return nil, 0, err
		}
		if p.At.UnixMicro() < at.UnixMicro() || (p.USD == nil && at.IsZero()) {
			continue
		}
		prevSince, prevID := since, id
		var nextUntil *time.Time
		if p.USD != nil {
			nextUntil = &p.Until
		}
		switch {
		case p.USD == nil:
			since = nil
		case *p.USD > rule.Threshold || (*p.USD == rule.Threshold && rule.Operator != "<="):
			since = nil
			if id != nil {
				result, err := tx.ExecContext(ctx, `UPDATE ops_alert_events SET status='resolved',resolved_at=$2 WHERE id=$1 AND status='firing'`, *id, now)
				if err != nil {
					return nil, 0, err
				}
				n, err := result.RowsAffected()
				if err != nil {
					return nil, 0, err
				}
				resolved += int(n)
				id = nil
			}
		default:
			if since == nil || until == nil || until.Before(p.At) || since.Before(version) {
				since = &now
			}
			if id == nil && now.Sub(*since) >= time.Duration(rule.SustainedMinutes)*time.Minute &&
				(fired == nil || now.Sub(*fired) >= time.Duration(rule.CooldownMinutes)*time.Minute) {
				var silenced bool
				err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM ops_alert_silences WHERE rule_id=$1
					AND platform=$2 AND group_id IS NOT DISTINCT FROM $3 AND region IS NOT DISTINCT FROM $4 AND until>$5)`,
					rule.ID, p.Platform, group, region, now).Scan(&silenced)
				if err != nil {
					return nil, 0, err
				}
				if !silenced {
					dims := map[string]any{"platform": p.Platform, "balance_subject": p.Subject, "account_id": p.AccountID}
					if group != nil {
						dims["group_id"] = *group
					}
					raw, err := json.Marshal(dims)
					if err != nil {
						return nil, 0, err
					}
					ev := &service.OpsAlertEvent{RuleID: rule.ID, Severity: rule.Severity, Status: service.OpsAlertStatusFiring,
						Title: rule.Name, Description: fmt.Sprintf("%s: USD %.2f %s %.2f (account #%d)", rule.MetricType, *p.USD, rule.Operator, rule.Threshold, p.AccountID),
						Dimensions: dims, MetricValue: p.USD, ThresholdValue: &rule.Threshold, FiredAt: now, CreatedAt: now}
					err = tx.QueryRowContext(ctx, `INSERT INTO ops_alert_events(rule_id,severity,status,title,description,metric_value,threshold_value,dimensions,fired_at,created_at)
						VALUES ($1,$2,'firing',$3,$4,$5,$6,$7::jsonb,$8,$8) RETURNING id`,
						ev.RuleID, ev.Severity, ev.Title, ev.Description, *ev.MetricValue, rule.Threshold, string(raw), now).Scan(&ev.ID)
					if err != nil {
						return nil, 0, err
					}
					events = append(events, ev)
					id, fired = &ev.ID, &now
				}
			}
		}
		if !at.IsZero() && at.UnixMicro() == p.At.UnixMicro() && since == prevSince && id == prevID &&
			((until == nil && nextUntil == nil) || (until != nil && nextUntil != nil && until.UnixMicro() == nextUntil.UnixMicro())) {
			continue
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO q_newapi_alert_subjects(rule_id,subject,observed_at,fresh_until,low_since,last_fired,event_id)
			VALUES ($1,$2,$3,$4,$5,$6,$7) ON CONFLICT(rule_id,subject) DO UPDATE SET observed_at=EXCLUDED.observed_at,
			fresh_until=EXCLUDED.fresh_until, low_since=EXCLUDED.low_since,last_fired=EXCLUDED.last_fired,event_id=EXCLUDED.event_id`,
			rule.ID, p.Subject, p.At, nextUntil, since, fired, id)
		if err != nil {
			return nil, 0, err
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM q_newapi_alert_subjects WHERE rule_id=$1 AND event_id IS NULL AND observed_at<$2`, rule.ID, now.Add(-72*time.Hour)); err != nil {
		return nil, 0, err
	}
	if err := tx.Commit(); err != nil {
		return nil, 0, err
	}
	return events, resolved, nil
}
