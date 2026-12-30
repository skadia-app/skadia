-- The gear assignment trigger keeps the handoff fields of the activity that
-- the rule worker reads, in the statement that writes the assignment.
CREATE OR REPLACE FUNCTION public.register_import_gear_assignment() RETURNS trigger LANGUAGE plpgsql
SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
DECLARE
    affected uuid[];
    owner_id uuid;
    act_id uuid;
    primary_changed boolean;
BEGIN
    IF TG_RELID <> 'public.activity_gear_assignments'::regclass
       OR TG_WHEN <> 'AFTER' OR TG_LEVEL <> 'ROW' OR TG_OP NOT IN ('INSERT', 'UPDATE', 'DELETE') THEN
        RAISE EXCEPTION 'unexpected gear assignment trigger';
    END IF;
    IF TG_OP = 'DELETE' THEN
        owner_id := OLD.user_id;
        act_id := OLD.activity_id;
        primary_changed := OLD.role_key = 'primary';
    ELSE
        owner_id := NEW.user_id;
        act_id := NEW.activity_id;
        primary_changed := NEW.role_key = 'primary' OR (TG_OP = 'UPDATE' AND OLD.role_key = 'primary');
    END IF;
    -- A session bound to an account registers assignments of that account only.
    IF current_setting('role') IN (public.skadia_db_role('skadia_account'), public.skadia_db_role('skadia_tool_rw'))
       AND owner_id IS DISTINCT FROM NULLIF(current_setting('app.current_user_id', true), '')::uuid THEN
        RAISE insufficient_privilege USING MESSAGE = 'gear assignment belongs to another account';
    END IF;
    IF primary_changed THEN
        UPDATE activities SET rule_unavailable_sources = array_remove(rule_unavailable_sources, 'gear')
        WHERE id = act_id AND user_id = owner_id AND 'gear' = ANY(rule_unavailable_sources);
    END IF;
    SELECT a.rule_pending_gear_ids INTO affected
    FROM activities a
    WHERE a.id = act_id AND a.user_id = owner_id
      AND (a.rule_gear_handoff_until > clock_timestamp() OR 'processing' = ANY(a.rule_unavailable_sources))
    FOR NO KEY UPDATE;
    IF NOT FOUND THEN
        RETURN NULL;
    END IF;
    IF TG_OP <> 'DELETE' THEN
        affected := array_append(affected, NEW.gear_id);
    END IF;
    IF TG_OP <> 'INSERT' THEN
        affected := array_append(affected, OLD.gear_id);
    END IF;
    PERFORM id FROM gear WHERE user_id = owner_id AND id = ANY(affected)
        ORDER BY id FOR NO KEY UPDATE;
    UPDATE activities SET rule_pending_gear_ids = ARRAY(
        SELECT DISTINCT id FROM unnest(affected) AS u(id) ORDER BY id
    ) WHERE id = act_id AND user_id = owner_id;
    RETURN NULL;
END $$;
REVOKE ALL ON FUNCTION public.register_import_gear_assignment() FROM PUBLIC;
INSERT INTO skadia_rules.routine(signature) VALUES ('register_import_gear_assignment()');

-- The assistant publishes a new time zone of the workshop without setting
-- the revision itself. Every other writer raises it in its own statement.
CREATE FUNCTION public.workshop_zone_revision() RETURNS trigger LANGUAGE plpgsql
SET search_path = pg_catalog, pg_temp AS $$
BEGIN
    IF NEW.revision IS NOT DISTINCT FROM OLD.revision
       AND current_setting('role') = public.skadia_db_role('skadia_tool_rw') THEN
        NEW.revision := OLD.revision + 1;
    END IF;
    RETURN NEW;
END $$;
REVOKE ALL ON FUNCTION public.workshop_zone_revision() FROM PUBLIC;
CREATE TRIGGER workshop_zone_revision BEFORE UPDATE OF zone ON public.workshop_accounts
    FOR EACH ROW EXECUTE FUNCTION public.workshop_zone_revision();

-- Publishing a history settles the takeover checks. The statement of the
-- assistant names the zone only. A new installation fixes the rights of the
-- function here, before the comparison below records them.
REVOKE ALL ON FUNCTION public.workshop_takeover_settled() FROM PUBLIC;
DROP TRIGGER workshop_takeover_settled ON public.workshop_accounts;
CREATE TRIGGER workshop_takeover_settled AFTER INSERT OR UPDATE OF taken_over_at, zone ON public.workshop_accounts
    FOR EACH ROW WHEN (NEW.taken_over_at IS NOT NULL) EXECUTE FUNCTION public.workshop_takeover_settled();

-- The comparison of installed rights covers these triggers as well.
DO $$
DECLARE original text := pg_get_functiondef('skadia_rules.actual(skadia_rules.class)'::regprocedure); revised text;
BEGIN
    revised := replace(original, $q$tgname IN ('skadia_account_guard','skadia_lock_only')$q$,
        $q$tgname IN ('skadia_account_guard','skadia_lock_only','register_import_gear_assignment','workshop_zone_revision','workshop_takeover_settled')$q$);
    IF revised IS NOT DISTINCT FROM original THEN
        RAISE EXCEPTION 'Unexpected trigger list in the comparison of installed rights';
    END IF;
    EXECUTE revised;
END
$$;
