CREATE TABLE IF NOT EXISTS q_api_key_policy (
    api_key_id BIGINT PRIMARY KEY REFERENCES api_keys(id) ON DELETE CASCADE,
    account_ids BIGINT[] NOT NULL DEFAULT '{}',
    max_input_tokens INTEGER NOT NULL DEFAULT 0 CHECK(max_input_tokens BETWEEN 0 AND 10000000),
    CHECK(cardinality(account_ids) <= 100)
);
DO $$
BEGIN
    IF EXISTS(SELECT 1 FROM pg_roles WHERE rolname='sub2api_app') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON q_api_key_policy TO sub2api_app;
    END IF;
END $$;
