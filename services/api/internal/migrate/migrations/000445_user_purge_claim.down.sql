-- Never discard the only durable evidence of an incomplete purge. Finish
-- those purges first; reverting application code does not make them restorable.
LOCK TABLE users IN ACCESS EXCLUSIVE MODE;
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM users WHERE purge_started_at IS NOT NULL) THEN
        RAISE EXCEPTION 'Cannot remove purge claim guard while claimed accounts remain';
    END IF;
END;
$$;
DROP TRIGGER users_purge_claim_guard ON users;
DROP FUNCTION guard_user_purge_claim();
ALTER TABLE users DROP CONSTRAINT users_purge_started_state;
ALTER TABLE users DROP COLUMN purge_started_at;
