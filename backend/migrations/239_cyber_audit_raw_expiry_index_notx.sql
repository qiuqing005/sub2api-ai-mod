CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_content_moderation_cyber_raw_expiry
    ON content_moderation_logs (created_at, id)
    WHERE action = 'cyber_policy' AND input_raw_purged_at IS NULL;
