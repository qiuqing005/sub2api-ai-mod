-- Group-level temporary billing multiplier.
-- The gateway evaluates temporary_rate_expires_at on every billing decision,
-- so no scheduler or cleanup task is required.
ALTER TABLE groups
    ADD COLUMN IF NOT EXISTS temporary_rate_enabled BOOLEAN NOT NULL DEFAULT FALSE,
    ADD COLUMN IF NOT EXISTS temporary_rate_multiplier DECIMAL(10,4) NOT NULL DEFAULT 1.0,
    ADD COLUMN IF NOT EXISTS temporary_rate_expires_at TIMESTAMPTZ NULL;

UPDATE groups
SET temporary_rate_multiplier = 1.0
WHERE temporary_rate_multiplier IS NULL OR temporary_rate_multiplier < 0;
