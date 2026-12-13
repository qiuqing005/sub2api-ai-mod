CREATE TABLE IF NOT EXISTS ticket_probe_logs (
    id BIGSERIAL PRIMARY KEY,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    account_id BIGINT NOT NULL,
    account_name VARCHAR(255) NOT NULL DEFAULT '',
    source VARCHAR(16) NOT NULL CHECK (source IN ('harvester', 'hunter', 'recovery')),
    model VARCHAR(128) NOT NULL,
    proxy_id BIGINT NOT NULL DEFAULT 0,
    proxy_name VARCHAR(255) NOT NULL DEFAULT '',
    proxy_endpoint VARCHAR(512) NOT NULL DEFAULT '',
    exit_ip VARCHAR(45) NOT NULL DEFAULT '',
    result VARCHAR(16) NOT NULL CHECK (result IN ('success', 'miss', 'error')),
    reason VARCHAR(32) NOT NULL DEFAULT '',
    status_code INTEGER NOT NULL DEFAULT 0 CHECK (status_code BETWEEN 0 AND 599),
    ticket_length INTEGER NOT NULL DEFAULT 0 CHECK (ticket_length >= 0),
    duration_ms BIGINT NOT NULL DEFAULT 0 CHECK (duration_ms >= 0)
);

-- Snapshots deliberately survive account/proxy deletion. No credential material.
CREATE INDEX IF NOT EXISTS idx_ticket_probe_logs_created
    ON ticket_probe_logs (created_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS idx_ticket_probe_logs_account_created
    ON ticket_probe_logs (account_id, created_at DESC, id DESC);
