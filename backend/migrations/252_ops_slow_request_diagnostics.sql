-- Separate from billing rows: bounded, expiring diagnostic bodies for slow API requests.
CREATE TABLE IF NOT EXISTS ops_slow_request_diagnostics (
    id BIGSERIAL PRIMARY KEY,
    request_id VARCHAR(128) NOT NULL,
    client_request_id VARCHAR(128) NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL,
    body_bytes BIGINT NOT NULL,
    body_status VARCHAR(64) NOT NULL,
    body_gzip BYTEA,
    metadata JSONB NOT NULL,
    CHECK (body_bytes >= 0),
    CHECK (octet_length(body_gzip) <= 262144)
);
CREATE INDEX IF NOT EXISTS idx_ops_slow_request_id ON ops_slow_request_diagnostics (request_id);
CREATE INDEX IF NOT EXISTS idx_ops_slow_client_id ON ops_slow_request_diagnostics (client_request_id);
CREATE INDEX IF NOT EXISTS idx_ops_slow_expiry ON ops_slow_request_diagnostics (expires_at);
