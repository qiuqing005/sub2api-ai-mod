-- A covered hour may contain no requests. Keep coverage independent of the rows.
CREATE TABLE IF NOT EXISTS q_group_usage_hours (
    bucket_start timestamptz PRIMARY KEY
);

CREATE TABLE IF NOT EXISTS q_group_usage_hourly (
    bucket_start timestamptz NOT NULL REFERENCES q_group_usage_hours(bucket_start) ON DELETE CASCADE,
    group_id bigint NOT NULL,
    requested_model text NOT NULL,
    upstream_model text NOT NULL,
    inbound_endpoint text NOT NULL,
    upstream_endpoint text NOT NULL,
    requests bigint NOT NULL,
    input_tokens bigint NOT NULL,
    output_tokens bigint NOT NULL,
    cache_creation_tokens bigint NOT NULL,
    cache_read_tokens bigint NOT NULL,
    total_cost numeric NOT NULL,
    actual_cost numeric NOT NULL,
    account_cost numeric NOT NULL,
    duration_sum bigint NOT NULL,
    duration_count bigint NOT NULL
);

CREATE INDEX IF NOT EXISTS q_group_usage_hourly_by_hour ON q_group_usage_hourly(bucket_start);
CREATE INDEX IF NOT EXISTS q_group_usage_hourly_by_group ON q_group_usage_hourly(group_id, bucket_start);

-- One check per statement, not per request. Current-hour inserts never touch
-- the rollup tables. A late write invalidates only the affected closed hours.
CREATE OR REPLACE FUNCTION q_invalidate_group_hours() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    cutoff timestamptz := date_trunc('hour', statement_timestamp(), 'UTC');
BEGIN
    IF TG_OP <> 'INSERT' THEN
        DELETE FROM q_group_usage_hours WHERE bucket_start IN
            (SELECT DISTINCT date_trunc('hour', created_at, 'UTC') FROM previous_rows WHERE created_at < cutoff);
    END IF;
    IF TG_OP <> 'DELETE' THEN
        IF EXISTS (SELECT 1 FROM changed_rows WHERE created_at < cutoff) THEN
            DELETE FROM q_group_usage_hours WHERE bucket_start IN
                (SELECT DISTINCT date_trunc('hour', created_at, 'UTC') FROM changed_rows WHERE created_at < cutoff);
        END IF;
    END IF;
    RETURN NULL;
END $$;
DROP TRIGGER IF EXISTS q_group_hour_insert ON usage_logs;
CREATE TRIGGER q_group_hour_insert AFTER INSERT ON usage_logs REFERENCING NEW TABLE AS changed_rows
    FOR EACH STATEMENT EXECUTE FUNCTION q_invalidate_group_hours();
DROP TRIGGER IF EXISTS q_group_hour_update ON usage_logs;
CREATE TRIGGER q_group_hour_update AFTER UPDATE ON usage_logs REFERENCING OLD TABLE AS previous_rows NEW TABLE AS changed_rows
    FOR EACH STATEMENT EXECUTE FUNCTION q_invalidate_group_hours();
DROP TRIGGER IF EXISTS q_group_hour_delete ON usage_logs;
CREATE TRIGGER q_group_hour_delete AFTER DELETE ON usage_logs REFERENCING OLD TABLE AS previous_rows
    FOR EACH STATEMENT EXECUTE FUNCTION q_invalidate_group_hours();
