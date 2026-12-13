-- No backfill: absence of a receipt cannot be interpreted as zero delivery.
ALTER TABLE usage_logs
    ADD COLUMN IF NOT EXISTS media_delivered_units integer,
    ADD COLUMN IF NOT EXISTS media_provider_units integer;
