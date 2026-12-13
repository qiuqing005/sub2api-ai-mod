-- Store the exact extracted prompt text only for blocked content-moderation
-- events. List APIs continue returning the short redacted input_excerpt;
-- administrators fetch input_raw explicitly from the log detail endpoint.
ALTER TABLE content_moderation_logs
    ADD COLUMN IF NOT EXISTS input_raw TEXT NOT NULL DEFAULT '';
