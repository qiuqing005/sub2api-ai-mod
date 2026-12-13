-- Codex pool analytics storage. These are bounded, derived tables only; no
-- existing high-write tables are altered by this migration.
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

CREATE TABLE IF NOT EXISTS codex_pool_coverage (
    bucket_start TIMESTAMPTZ PRIMARY KEY,
    computed_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- One row per UTC hour, source account, and served group. account_id = 0 is
-- reserved for aggregate error-only rows.
CREATE TABLE IF NOT EXISTS codex_pool_hours (
    bucket_start           TIMESTAMPTZ NOT NULL,
    account_id             BIGINT NOT NULL,
    group_id               BIGINT NOT NULL DEFAULT 0,
    cost_usd               NUMERIC(20, 10) NOT NULL DEFAULT 0,
    requests               BIGINT NOT NULL DEFAULT 0,
    duration_ms            NUMERIC(20, 4) NOT NULL DEFAULT 0,
    first_token_ms         NUMERIC(20, 4) NOT NULL DEFAULT 0,
    first_token_samples    BIGINT NOT NULL DEFAULT 0,
    input_tokens           BIGINT NOT NULL DEFAULT 0,
    cache_read_tokens      BIGINT NOT NULL DEFAULT 0,
    errors                 BIGINT NOT NULL DEFAULT 0,
    computed_at            TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (bucket_start, account_id, group_id)
);

CREATE INDEX IF NOT EXISTS idx_codex_pool_hours_account_bucket
    ON codex_pool_hours (account_id, bucket_start DESC);
CREATE INDEX IF NOT EXISTS idx_codex_pool_hours_group_bucket
    ON codex_pool_hours (group_id, bucket_start DESC);

-- Ten-second snapshots are JSON maps of numeric IDs to active slot counts.
-- group_slots always includes group_id = 0 for the simultaneous account total.
CREATE TABLE IF NOT EXISTS codex_pool_samples (
    bucket_start           TIMESTAMPTZ PRIMARY KEY,
    account_slots          JSONB NOT NULL DEFAULT '{}'::jsonb,
    group_slots            JSONB NOT NULL DEFAULT '{}'::jsonb,
    updated_at             TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- A group_id of zero is the simultaneous total of the account-slot map, not
-- the sum of individual group peaks.
CREATE TABLE IF NOT EXISTS codex_pool_peak_hours (
    bucket_start           TIMESTAMPTZ NOT NULL,
    group_id               BIGINT NOT NULL,
    peak                   INTEGER NOT NULL DEFAULT 0,
    samples                INTEGER NOT NULL DEFAULT 0,
    updated_at             TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (bucket_start, group_id)
);

CREATE INDEX IF NOT EXISTS idx_codex_pool_peak_hours_group_bucket
    ON codex_pool_peak_hours (group_id, bucket_start DESC);

-- One resumable source-watermark for the collector/backfill worker.
CREATE TABLE IF NOT EXISTS codex_pool_backfill_state (
    id                     SMALLINT PRIMARY KEY CHECK (id = 1),
    cursor_at              TIMESTAMPTZ NOT NULL,
    updated_at             TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- Learned account estimates contain numeric snapshots only.
CREATE TABLE IF NOT EXISTS codex_pool_estimate_states (
    account_id             BIGINT PRIMARY KEY,
    total_usd              NUMERIC(20, 10) NOT NULL,
    observed_at            TIMESTAMPTZ NOT NULL,
    window_end             TIMESTAMPTZ NOT NULL,
    used_percent           NUMERIC(10, 4) NOT NULL,
    learned_at             TIMESTAMPTZ NOT NULL,
    updated_at             TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_codex_pool_estimate_states_observed_at
    ON codex_pool_estimate_states (observed_at DESC);

-- Preferences are scoped to an administrator and contain the module JSON
-- only; account credentials and reset-credit identifiers are never stored.
CREATE TABLE IF NOT EXISTS codex_pool_preferences (
    admin_user_id          BIGINT PRIMARY KEY,
    preferences            JSONB NOT NULL,
    updated_at             TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- Candidate-model outputs are stored separately from outcomes so validation
-- always compares against what was known at issuance time. There is one
-- immutable prediction per served group and target UTC hour.
CREATE TABLE IF NOT EXISTS codex_pool_forecasts (
    group_id                       BIGINT NOT NULL CHECK (group_id > 0),
    target_at                      TIMESTAMPTZ NOT NULL,
    issued_at                      TIMESTAMPTZ NOT NULL,
    prediction_recent_usd          NUMERIC(20, 10) NOT NULL CHECK (prediction_recent_usd >= 0 AND prediction_recent_usd::text <> 'NaN'),
    prediction_hour_of_day_usd     NUMERIC(20, 10) NOT NULL CHECK (prediction_hour_of_day_usd >= 0 AND prediction_hour_of_day_usd::text <> 'NaN'),
    prediction_hour_of_week_usd    NUMERIC(20, 10) NOT NULL CHECK (prediction_hour_of_week_usd >= 0 AND prediction_hour_of_week_usd::text <> 'NaN'),
    created_at                     TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (group_id, target_at),
    CHECK (target_at = (date_trunc('hour', target_at AT TIME ZONE 'UTC') AT TIME ZONE 'UTC')),
    CHECK (issued_at <= target_at - INTERVAL '24 hours')
);

CREATE INDEX IF NOT EXISTS idx_codex_pool_forecasts_target_group
    ON codex_pool_forecasts (target_at DESC, group_id ASC);

COMMENT ON TABLE codex_pool_hours IS 'UTC Codex pool hourly aggregates. account_id=0 contains aggregate error-only rows.';
COMMENT ON TABLE codex_pool_samples IS 'UTC ten-second Codex pool slot samples; numeric slot maps only.';
COMMENT ON TABLE codex_pool_peak_hours IS 'UTC hourly simultaneous slot peaks; group 0 is the account-map total.';
COMMENT ON TABLE codex_pool_forecasts IS 'Immutable candidate-model cost predictions per group and target UTC hour.';
