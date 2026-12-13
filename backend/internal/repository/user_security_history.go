package repository

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

func (r *userRepository) ReadUserSecurity(ctx context.Context, uid int64, kind string, before service.UserSecurityCursor) (*service.UserSecurityPage, error) {
	// Keep the returned object independent of the administrator's moderation DTO.
	// The database never reads inputs, triggered keywords, scores or rule details.
	requests := `SELECT id, created_at AS sort_at, created_at AS occurred_at, NULL::timestamptz AS released_at,
		CASE WHEN mode='cyber_log_only' THEN 'observed'
		     WHEN action IN ('block','hash_block','keyword_block','cyber_policy') THEN 'request_blocked'
		     ELSE 'observed' END AS kind,
		CASE WHEN action='cyber_policy' THEN 'upstream_policy' ELSE 'site_policy' END AS reason, auto_banned
		FROM content_moderation_logs WHERE user_id=u.id AND flagged AND action IN ('allow','block','hash_block','keyword_block','cyber_policy')
		AND ($2::timestamptz IS NULL OR (created_at,id)<($2,$3)) ORDER BY created_at DESC,id DESC LIMIT $4`
	periods := `SELECT id, COALESCE(started_at,released_at) AS sort_at, started_at AS occurred_at, released_at,
		'account_restriction' AS kind, 'account_status_change' AS reason, false AS auto_banned FROM q_user_security_periods WHERE user_id=u.id
		AND ($2::timestamptz IS NULL OR (COALESCE(started_at,released_at),id)<($2,$3))
		ORDER BY sort_at DESC,id DESC LIMIT $4`
	var selected string
	switch kind {
	case "requests":
		selected = requests
	case "account":
		selected = periods
	default:
		return nil, fmt.Errorf("invalid security history scope")
	}
	var stamp any
	if before.ID > 0 {
		stamp = before.At
	}
	rows, err := r.sql.QueryContext(ctx, `SELECT u.status,e.id,e.sort_at,e.occurred_at,e.released_at,e.kind,e.reason,COALESCE(e.auto_banned,false)
		FROM users u LEFT JOIN LATERAL (`+selected+`) e ON true
		WHERE u.id=$1 AND u.deleted_at IS NULL ORDER BY e.sort_at DESC,e.id DESC`, uid, stamp, before.ID, service.UserSecurityPageSize+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	page := &service.UserSecurityPage{Items: []service.UserSecurityItem{}}
	var last service.UserSecurityCursor
	for rows.Next() {
		var id sql.NullInt64
		var sorted sql.NullTime
		var item service.UserSecurityItem
		var kind, reason sql.NullString
		if err := rows.Scan(&page.AccountStatus, &id, &sorted, &item.OccurredAt, &item.ReleasedAt, &kind, &reason, &item.AccountDisabledAtEvent); err != nil {
			return nil, err
		}
		if !id.Valid {
			continue
		}
		if len(page.Items) == service.UserSecurityPageSize {
			page.NextCursor = last.String()
			break
		}
		last = service.UserSecurityCursor{ID: id.Int64, At: sorted.Time}
		item.Type, item.Reason = kind.String, reason.String
		page.Items = append(page.Items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if page.AccountStatus == "" {
		return nil, service.ErrUserNotFound
	}
	return page, nil
}
