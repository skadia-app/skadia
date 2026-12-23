-- Outcome of the automatic switch of an account to the dated workshop
-- history. Derived state: the background job writes it. Every account
-- that has not switched keeps a row, 'pending' until its first outcome, so
-- the background sweep reads these rows instead of every account. It is
-- not part of the workshop revision, so recording an outcome never
-- invalidates a preview.
CREATE TABLE workshop_takeover_checks (
    user_id uuid PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    outcome text NOT NULL CHECK (outcome IN ('pending','activated','unbalanced','blocked','error')),
    reason text NOT NULL DEFAULT '',
    details jsonb NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(details) = 'object'),
    -- workshop_accounts.revision the outcome is based on; NULL when unknown.
    checked_revision bigint,
    checked_at timestamptz NOT NULL DEFAULT now(),
    zone text NOT NULL DEFAULT '',
    zone_source text NOT NULL DEFAULT '',
    -- Before/after totals and readings shown after an automatic switch.
    reconciliation jsonb CHECK (reconciliation IS NULL OR jsonb_typeof(reconciliation) = 'object'),
    attempts integer NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    next_attempt_at timestamptz,
    last_error text,
    -- An attempt that had to stop without an outcome (the account was
    -- busy, changed meanwhile or a restore was running) keeps the outcome
    -- and waits until skipped_until; repeated skips wait longer.
    skips integer NOT NULL DEFAULT 0 CHECK (skips >= 0),
    skipped_until timestamptz,
    CHECK ((outcome = 'error') = (next_attempt_at IS NOT NULL)),
    CHECK (outcome <> 'activated' OR reconciliation IS NOT NULL)
);
-- The sweep's candidates; switched accounts leave this index.
CREATE INDEX workshop_takeover_checks_open ON workshop_takeover_checks (user_id)
    WHERE outcome <> 'activated';

ALTER TABLE workshop_takeover_checks ENABLE ROW LEVEL SECURITY;
CREATE POLICY workshop_owner ON workshop_takeover_checks
    USING (user_id = nullif(current_setting('app.current_user_id', true), '')::uuid)
    WITH CHECK (user_id = nullif(current_setting('app.current_user_id', true), '')::uuid);

-- New accounts start pending. The function runs with the privileges of its
-- owner, because an account is created before any row security context
-- exists; it writes only the row of the new account.
CREATE FUNCTION workshop_takeover_pending() RETURNS trigger LANGUAGE plpgsql
    SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
BEGIN
    INSERT INTO workshop_takeover_checks (user_id, outcome) VALUES (NEW.id, 'pending')
    ON CONFLICT (user_id) DO NOTHING;
    RETURN NULL;
END $$;
CREATE TRIGGER workshop_takeover_pending AFTER INSERT ON users
    FOR EACH ROW EXECUTE FUNCTION workshop_takeover_pending();
-- An account that switches by any other way (the user's own takeover, a
-- restored history) leaves the sweep too. The row of an automatic switch
-- is written as 'activated' later in the same transaction.
CREATE FUNCTION workshop_takeover_settled() RETURNS trigger LANGUAGE plpgsql
    SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
BEGIN
    DELETE FROM workshop_takeover_checks WHERE user_id = NEW.user_id AND outcome <> 'activated';
    RETURN NULL;
END $$;
CREATE TRIGGER workshop_takeover_settled AFTER INSERT OR UPDATE OF taken_over_at ON workshop_accounts
    FOR EACH ROW WHEN (NEW.taken_over_at IS NOT NULL) EXECUTE FUNCTION workshop_takeover_settled();
INSERT INTO workshop_takeover_checks (user_id, outcome)
SELECT u.id, 'pending' FROM users u
WHERE NOT EXISTS (SELECT FROM workshop_accounts a WHERE a.user_id = u.id AND a.taken_over_at IS NOT NULL);

-- A restore whose workshop records the account could not take keeps the
-- account's own history, restores everything else and records why here.
-- The workshop review lists the notice until the user dismisses it.
-- archive identifies the account the archive comes from; restoring an
-- archive of it again with the same result reopens the same notice instead
-- of adding another, and a complete restore closes it.
CREATE TABLE workshop_restore_notices (
    user_id uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    id uuid NOT NULL DEFAULT gen_random_uuid(),
    reason text NOT NULL CHECK (reason IN ('history_differs','legacy_into_history','own_equipment','incomplete_archive')),
    archive text NOT NULL CHECK (archive <> ''),
    exported_at timestamptz,
    details jsonb NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(details) = 'object'),
    recorded_at timestamptz NOT NULL DEFAULT now(),
    dismissed_at timestamptz,
    PRIMARY KEY (user_id, id),
    UNIQUE (user_id, archive, reason)
);
ALTER TABLE workshop_restore_notices ENABLE ROW LEVEL SECURITY;
CREATE POLICY workshop_owner ON workshop_restore_notices
    USING (user_id = nullif(current_setting('app.current_user_id', true), '')::uuid)
    WITH CHECK (user_id = nullif(current_setting('app.current_user_id', true), '')::uuid);
