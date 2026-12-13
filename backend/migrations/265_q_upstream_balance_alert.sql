-- One notification state per confirmed balance, recipient and policy.
-- The subject is a digest: no addresses, upstream keys or response bodies.
CREATE TABLE IF NOT EXISTS q_upstream_balance_alert (
    subject text PRIMARY KEY,
    observed_at timestamptz NOT NULL,
    last_low timestamptz,
    lease_until timestamptz,
    lease_id text
);
