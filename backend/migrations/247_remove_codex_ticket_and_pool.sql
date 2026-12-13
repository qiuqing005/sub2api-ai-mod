-- Remove the retired Codex ticket/hunter and pool analytics feature.
DROP TABLE IF EXISTS ticket_probe_logs;
DROP TABLE IF EXISTS codex_pool_forecasts;
DROP TABLE IF EXISTS codex_pool_preferences;
DROP TABLE IF EXISTS codex_pool_estimate_states;
DROP TABLE IF EXISTS codex_pool_backfill_state;
DROP TABLE IF EXISTS codex_pool_peak_hours;
DROP TABLE IF EXISTS codex_pool_samples;
DROP TABLE IF EXISTS codex_pool_hours;
DROP TABLE IF EXISTS codex_pool_coverage;

UPDATE accounts
SET extra = COALESCE((
    SELECT jsonb_object_agg(entry.key, entry.value)
    FROM jsonb_each(COALESCE(accounts.extra, '{}'::jsonb)) AS entry
    WHERE entry.key NOT LIKE 'codex_turn_ticket:%'
      AND entry.key NOT LIKE 'openai_turn_state_%'
), '{}'::jsonb)
WHERE extra IS NOT NULL
  AND (
      extra::text LIKE '%codex_turn_ticket:%'
      OR extra::text LIKE '%openai_turn_state_%'
  );

DELETE FROM settings
WHERE key IN (
    'openai_codex_ticket_enabled',
    'openai_codex_ticket_harvest_proxy_url',
    'openai_codex_ticket_fail_closed'
);

DELETE FROM usage_logs
WHERE request_type = 6;

ALTER TABLE usage_logs
    DROP CONSTRAINT IF EXISTS usage_logs_request_type_check;

ALTER TABLE usage_logs
    ADD CONSTRAINT usage_logs_request_type_check
    CHECK (request_type >= 0 AND request_type <= 5);
