CREATE TABLE IF NOT EXISTS q_newapi_balance_history (
    account_id bigint NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    binding text NOT NULL,
    observed_at timestamptz NOT NULL,
    status text NOT NULL,
    http_status integer NOT NULL,
    reason text NOT NULL DEFAULT '',
    last_success_at timestamptz,
    reading jsonb,
    PRIMARY KEY (account_id, observed_at)
);
