-- Full request JSON is administrator-only. Expiry removes payloads, not records.
ALTER TABLE content_moderation_logs
    ADD COLUMN IF NOT EXISTS input_raw_full TEXT,
    ADD COLUMN IF NOT EXISTS input_raw_purged_at TIMESTAMPTZ;
