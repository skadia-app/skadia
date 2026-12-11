-- Pending stream-only recomputes of derived activity results.
--
-- A row marks an activity whose effective totals changed: the results that
-- are derived from the effective stream (segments, best efforts, climbs,
-- stops, intervals, laps, load) must be recomputed. The row is written in
-- the same transaction as the effective change, so a pending recompute is
-- never lost between the commit and the start of the background job that
-- drains the rows of a user. The rows are regenerable markers, not user
-- data.
--
-- requested_at is bumped on every re-enqueue; a worker deletes a row only
-- when requested_at still equals the value it claimed, so a change during a
-- run keeps the row. bulk is AND-merged on re-enqueue: a request from a
-- single (non-batch) change wins.

CREATE TABLE activity_derived_recompute_queue (
    activity_id   UUID        PRIMARY KEY REFERENCES activities(id) ON DELETE CASCADE,
    user_id       UUID        NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    requested_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    bulk          BOOLEAN     NOT NULL DEFAULT false,
    attempts      INT         NOT NULL DEFAULT 0,
    last_error    TEXT
);

CREATE INDEX idx_activity_derived_recompute_queue_user
    ON activity_derived_recompute_queue (user_id, bulk, requested_at);

-- user_id must equal the activity's owner.
CREATE OR REPLACE FUNCTION activity_derived_recompute_queue_user_match()
RETURNS TRIGGER
LANGUAGE plpgsql
AS $$
DECLARE
    owner_id UUID;
BEGIN
    SELECT user_id INTO owner_id FROM activities WHERE id = NEW.activity_id;
    IF owner_id IS NULL THEN
        RAISE EXCEPTION 'activity_derived_recompute_queue_user_match missing referenced row';
    END IF;
    IF NEW.user_id <> owner_id THEN
        RAISE EXCEPTION 'activity_derived_recompute_queue_user_match user_id mismatch';
    END IF;
    RETURN NEW;
END;
$$;

CREATE TRIGGER trg_activity_derived_recompute_queue_user_match
BEFORE INSERT OR UPDATE OF user_id, activity_id
ON activity_derived_recompute_queue
FOR EACH ROW
EXECUTE FUNCTION activity_derived_recompute_queue_user_match();

ALTER TABLE activity_derived_recompute_queue ENABLE ROW LEVEL SECURITY;

GRANT SELECT ON activity_derived_recompute_queue TO skadia_readonly;

CREATE POLICY user_isolation_direct ON activity_derived_recompute_queue
    FOR SELECT TO skadia_readonly
    USING (user_id = current_setting('app.current_user_id')::uuid);
