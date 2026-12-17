-- Stop older purge workers before rollout: they do not establish this claim.
-- New purge code fails closed until this column and guard are installed.
ALTER TABLE users ADD COLUMN purge_started_at TIMESTAMPTZ;
ALTER TABLE users ADD CONSTRAINT users_purge_started_state
    CHECK (purge_started_at IS NULL OR (deleted_at IS NOT NULL AND is_active IS FALSE));

-- Keep the irreversible boundary after failed or interrupted purge attempts.
-- Enforce it for every restore writer, including older application versions.
CREATE FUNCTION guard_user_purge_claim() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF OLD.purge_started_at IS NOT NULL AND (
        NEW.purge_started_at IS DISTINCT FROM OLD.purge_started_at
        OR NEW.deleted_at IS DISTINCT FROM OLD.deleted_at
        OR NEW.is_active IS DISTINCT FROM false
    ) THEN
        RAISE EXCEPTION 'Account deletion has already started'
            USING ERRCODE = '23514', CONSTRAINT = 'users_purge_irreversible';
    END IF;
    RETURN NEW;
END;
$$;

CREATE TRIGGER users_purge_claim_guard
BEFORE UPDATE ON users FOR EACH ROW EXECUTE FUNCTION guard_user_purge_claim();
