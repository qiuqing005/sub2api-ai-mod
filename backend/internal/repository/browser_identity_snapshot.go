package repository

import (
	"context"
	"encoding/json"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

// A single PostgreSQL snapshot replaces a settings query plus a full account,
// group and proxy load. Fetch only the fields consumed by AcquireAccount.
func (r *settingRepository) BrowserOperationAccount(ctx context.Context, id int64) (*service.Account, error) {
	rows, err := r.client.QueryContext(ctx, `
WITH flag AS (
  SELECT COALESCE((SELECT value = 'true' FROM settings WHERE key='browser_identity_enabled'),true) AS enabled
)
SELECT flag.enabled, COALESCE(a.id,0), COALESCE(a.platform,''), COALESCE(a.type,''),
       a.parent_account_id, a.proxy_id, COALESCE(p.id,0), COALESCE(p.protocol,''), COALESCE(p.host,''),
       COALESCE(p.port,0), COALESCE(p.username,''), COALESCE(p.password,''),
       jsonb_build_object('email',a.credentials->'email','chatgpt_account_id',a.credentials->'chatgpt_account_id',
          'chatgpt_user_id',a.credentials->'chatgpt_user_id','sub',a.credentials->'sub','team_id',a.credentials->'team_id'),
       jsonb_build_object('browser_id_mode',a.extra->'browser_id_mode','browser_id_lang',a.extra->'browser_id_lang',
          'browser_id_seed',a.extra->'browser_id_seed','browser_id_gen',a.extra->'browser_id_gen',
          'browser_id_revision',a.extra->'browser_id_revision','browser_id_template',a.extra->'browser_id_template',
          'browser_id_handover_status',a.extra->'browser_id_handover_status','org_uuid',a.extra->'org_uuid',
          'account_uuid',a.extra->'account_uuid','email_address',a.extra->'email_address',
          'enable_tls_fingerprint',a.extra->'enable_tls_fingerprint','tls_fingerprint_profile_id',a.extra->'tls_fingerprint_profile_id')
FROM flag LEFT JOIN accounts a ON flag.enabled AND a.id=$1 AND a.deleted_at IS NULL
LEFT JOIN proxies p ON p.id=a.proxy_id AND p.deleted_at IS NULL`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return nil, err
		}
		return nil, service.ErrAccountNotFound
	}
	var enabled bool
	var a service.Account
	var p service.Proxy
	var credentials, extra []byte
	if err := rows.Scan(&enabled, &a.ID, &a.Platform, &a.Type, &a.ParentAccountID, &a.ProxyID, &p.ID, &p.Protocol, &p.Host, &p.Port, &p.Username, &p.Password, &credentials, &extra); err != nil {
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if !enabled {
		return nil, nil
	}
	if a.ID == 0 {
		return nil, service.ErrAccountNotFound
	}
	if p.ID > 0 {
		a.Proxy = &p
	}
	if err := json.Unmarshal(credentials, &a.Credentials); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(extra, &a.Extra); err != nil {
		return nil, err
	}
	return &a, nil
}
