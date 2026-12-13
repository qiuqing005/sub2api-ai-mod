-- The legacy 037 file includes a Goose Down section. Our runner executes
-- plain SQL, so a newly upgraded database may lack the original table.
CREATE TABLE IF NOT EXISTS ops_alert_silences (
    id bigserial PRIMARY KEY,
    rule_id bigint NOT NULL,
    platform varchar(64) NOT NULL,
    group_id bigint,
    region varchar(64),
    until timestamptz NOT NULL,
    reason text,
    created_by bigint,
    created_at timestamptz NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_ops_alert_silences_lookup
    ON ops_alert_silences (rule_id, platform, group_id, region, until);

CREATE TABLE IF NOT EXISTS q_newapi_alert_subjects (
    rule_id bigint NOT NULL REFERENCES ops_alert_rules(id) ON DELETE CASCADE,
    subject text NOT NULL,
    observed_at timestamptz NOT NULL,
    fresh_until timestamptz,
    low_since timestamptz,
    last_fired timestamptz,
    event_id bigint REFERENCES ops_alert_events(id) ON DELETE SET NULL,
    PRIMARY KEY (rule_id, subject)
);
