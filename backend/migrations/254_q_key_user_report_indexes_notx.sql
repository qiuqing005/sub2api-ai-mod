-- Keep the narrower actual_cost index for key-list queries.
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_usage_logs_api_key_created_stats
    ON usage_logs (api_key_id, created_at)
    INCLUDE (user_id, input_tokens, output_tokens, cache_creation_tokens, cache_read_tokens, total_cost, actual_cost, duration_ms);

CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_usage_logs_user_created_dims
    ON usage_logs (user_id, created_at)
    INCLUDE (group_id, account_id, input_tokens, output_tokens, cache_creation_tokens, cache_read_tokens, total_cost, actual_cost, duration_ms);
