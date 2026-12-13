-- Expose whether administrator-only raw audit input had to be bounded. Existing
-- rows remain untouched; the detail query derives their stored length when the
-- metadata is zero, avoiding a table rewrite during deployment.
ALTER TABLE content_moderation_logs
    ADD COLUMN IF NOT EXISTS input_raw_truncated BOOLEAN NOT NULL DEFAULT FALSE,
    ADD COLUMN IF NOT EXISTS input_raw_original_length BIGINT NOT NULL DEFAULT 0;
