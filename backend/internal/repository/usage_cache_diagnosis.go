package repository

import (
	"context"
	"encoding/json"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

// The existing (api_key_id, created_at) index bounds both probes to one key and 24 hours.
// Reject zero-input cache-read rows because force-cache billing has no persisted flag.
const cacheDiagnosisSQL = `
WITH anchor AS (SELECT * FROM usage_logs WHERE id=$1), previous AS (
 SELECT p.* FROM usage_logs p, anchor a
 WHERE a.session_id IS NOT NULL AND a.session_id <> ''
   AND p.api_key_id=a.api_key_id AND p.user_id=a.user_id
   AND p.group_id IS NOT DISTINCT FROM a.group_id AND p.session_id=a.session_id
   AND p.created_at >= a.created_at - interval '24 hours'
   AND (p.created_at,p.id) < (a.created_at,a.id)
   AND COALESCE(p.billing_mode,'') IN ('','token')
   AND p.input_tokens >= 0 AND p.cache_creation_tokens >= 0 AND p.cache_read_tokens >= 0
   AND p.input_tokens::bigint+p.cache_creation_tokens::bigint+p.cache_read_tokens::bigint > 0
   AND NOT (p.input_tokens=0 AND p.cache_read_tokens>0)
   AND NOT COALESCE(p.cache_ttl_overridden,false)
   AND COALESCE(p.image_count,0)=0 AND COALESCE(p.image_input_tokens,0)=0
   AND COALESCE(p.image_output_tokens,0)=0 AND COALESCE(p.video_count,0)=0
   AND COALESCE(p.media_delivered_units,0)=0 AND COALESCE(p.media_provider_units,0)=0
 ORDER BY p.created_at DESC,p.id DESC LIMIT 5
), nearest AS (
 SELECT * FROM previous ORDER BY created_at DESC,id DESC LIMIT 1
), payload AS (
 SELECT 'current' AS kind, a.* FROM anchor a
 UNION ALL SELECT 'previous' AS kind, p.* FROM previous p
), mapped AS (
 SELECT kind, created_at, id, json_build_object(
  'session_id',COALESCE(session_id,''), 'account_id',account_id, 'channel_id',channel_id,
  'model',COALESCE(model,''), 'upstream_model',COALESCE(upstream_model,''),
  'response_model',COALESCE(upstream_response_model,''), 'input',input_tokens,
  'creation',cache_creation_tokens, 'read',cache_read_tokens,
  'missing_tokens',input_tokens IS NULL OR cache_creation_tokens IS NULL OR cache_read_tokens IS NULL,
  'billing_mode',COALESCE(billing_mode,''),
  'image_count',COALESCE(image_count,0), 'image_input',COALESCE(image_input_tokens,0),
  'image_output',COALESCE(image_output_tokens,0), 'video_count',COALESCE(video_count,0),
  'media_delivered',COALESCE(media_delivered_units,0), 'media_provider',COALESCE(media_provider_units,0),
  'cache_ttl_overridden',COALESCE(cache_ttl_overridden,false),
  'compaction',COALESCE(native_compaction_v2,false), 'retry_count',COALESCE(retry_count,0), 'created_at',created_at
 ) AS row FROM payload
)
SELECT json_build_object(
 'current',(SELECT row FROM mapped WHERE kind='current'),
 'history',(SELECT json_agg(row ORDER BY created_at DESC,id DESC) FROM mapped WHERE kind='previous'),
 'compaction_between', EXISTS (
  SELECT 1 FROM usage_logs x, anchor a, nearest p
  WHERE x.api_key_id=a.api_key_id AND x.user_id=a.user_id
    AND x.group_id IS NOT DISTINCT FROM a.group_id AND x.session_id=a.session_id
    AND x.created_at >= p.created_at AND x.created_at <= a.created_at
    AND (x.created_at,x.id) > (p.created_at,p.id) AND (x.created_at,x.id) <= (a.created_at,a.id)
    AND x.native_compaction_v2
 )) FROM anchor`

func (r *usageLogRepository) CacheDiagnosisRows(ctx context.Context, id int64) (*service.CacheDiagnosisRows, error) {
	var raw []byte
	if err := scanSingleRow(ctx, r.sql, cacheDiagnosisSQL, []any{id}, &raw); err != nil {
		return nil, err
	}
	var result service.CacheDiagnosisRows
	if err := json.Unmarshal(raw, &result); err != nil {
		return nil, err
	}
	if len(result.History) > 0 {
		result.Previous = &result.History[0]
	}
	return &result, nil
}
