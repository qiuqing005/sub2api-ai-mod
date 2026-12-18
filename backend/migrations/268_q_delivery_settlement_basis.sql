-- Older records contain the amount but cannot prove the delivery basis.
ALTER TABLE q_failed_request_settlements
    ADD COLUMN IF NOT EXISTS partial_delivery BOOLEAN;
