CREATE TABLE IF NOT EXISTS q_failed_request_settlements (
    user_id BIGINT NOT NULL,
    api_key_id BIGINT NOT NULL,
    request_id TEXT NOT NULL,
    correlation_id TEXT,
    balance_usd NUMERIC(20,8) NOT NULL,
    subscription_usd NUMERIC(20,8) NOT NULL,
    PRIMARY KEY (user_id, api_key_id, request_id)
);
CREATE INDEX IF NOT EXISTS idx_q_failed_settlement_correlation
    ON q_failed_request_settlements (user_id, api_key_id, correlation_id) WHERE correlation_id IS NOT NULL;
