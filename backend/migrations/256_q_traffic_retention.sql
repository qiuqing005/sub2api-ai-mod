CREATE TABLE IF NOT EXISTS user_traffic_retention (
    singleton BOOLEAN PRIMARY KEY CHECK (singleton),
    retained_from TIMESTAMPTZ NOT NULL
);
INSERT INTO user_traffic_retention(singleton, retained_from)
VALUES (TRUE, TIMESTAMPTZ '0001-01-01 00:00:00+00')
ON CONFLICT DO NOTHING;
