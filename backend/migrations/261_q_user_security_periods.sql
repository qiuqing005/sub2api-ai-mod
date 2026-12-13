-- No backfill: neither a user's updated_at nor a past moderation hit proves
-- when their account status actually changed.
SET LOCAL lock_timeout = '2s';
CREATE TABLE IF NOT EXISTS q_user_security_periods (
    id bigserial PRIMARY KEY,
    user_id bigint NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    started_at timestamptz,
    released_at timestamptz,
    CHECK (started_at IS NOT NULL OR released_at IS NOT NULL)
);
CREATE INDEX IF NOT EXISTS idx_q_user_security_periods_recent ON q_user_security_periods (user_id, id DESC);
CREATE UNIQUE INDEX IF NOT EXISTS idx_q_user_security_periods_open ON q_user_security_periods (user_id) WHERE released_at IS NULL;

CREATE OR REPLACE FUNCTION q_record_user_security_period() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.status = 'disabled' THEN
        INSERT INTO q_user_security_periods (user_id, started_at) VALUES (NEW.id, clock_timestamp());
    ELSE
        UPDATE q_user_security_periods SET released_at = clock_timestamp()
        WHERE user_id = NEW.id AND released_at IS NULL;
        IF NOT FOUND THEN
            INSERT INTO q_user_security_periods (user_id, released_at) VALUES (NEW.id, clock_timestamp());
        END IF;
    END IF;
    DELETE FROM q_user_security_periods WHERE user_id = NEW.id AND id < (
        SELECT id FROM q_user_security_periods WHERE user_id = NEW.id ORDER BY id DESC OFFSET 255 LIMIT 1
    );
    RETURN NEW;
END;
$$;
DROP TRIGGER IF EXISTS trg_q_user_security_status ON users;
CREATE TRIGGER trg_q_user_security_status AFTER UPDATE OF status ON users FOR EACH ROW
WHEN (OLD.status IS DISTINCT FROM NEW.status AND
    (NEW.status = 'disabled' OR (OLD.status = 'disabled' AND NEW.status = 'active')))
EXECUTE FUNCTION q_record_user_security_period();
DROP TRIGGER IF EXISTS trg_q_user_security_created_disabled ON users;
CREATE TRIGGER trg_q_user_security_created_disabled AFTER INSERT ON users FOR EACH ROW
WHEN (NEW.status = 'disabled') EXECUTE FUNCTION q_record_user_security_period();
