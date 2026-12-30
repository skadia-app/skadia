DO $$
DECLARE original text := pg_get_functiondef('skadia_rules.actual(skadia_rules.class)'::regprocedure); revised text;
BEGIN
    revised := replace(original, $q$tgname IN ('skadia_account_guard','skadia_lock_only','register_import_gear_assignment','workshop_zone_revision','workshop_takeover_settled')$q$,
        $q$tgname IN ('skadia_account_guard','skadia_lock_only')$q$);
    IF revised IS NOT DISTINCT FROM original THEN
        RAISE EXCEPTION 'Unexpected trigger list in the comparison of installed rights';
    END IF;
    EXECUTE revised;
END
$$;

DROP TRIGGER workshop_takeover_settled ON public.workshop_accounts;
CREATE TRIGGER workshop_takeover_settled AFTER INSERT OR UPDATE OF taken_over_at ON public.workshop_accounts
    FOR EACH ROW WHEN (NEW.taken_over_at IS NOT NULL) EXECUTE FUNCTION public.workshop_takeover_settled();
DROP TRIGGER workshop_zone_revision ON public.workshop_accounts;
DROP FUNCTION public.workshop_zone_revision();

-- Recreate the function, so that it has the rights of a new one again.
DELETE FROM skadia_rules.routine WHERE signature = 'register_import_gear_assignment()';
DROP TRIGGER register_import_gear_assignment ON public.activity_gear_assignments;
DROP FUNCTION public.register_import_gear_assignment();
CREATE FUNCTION public.register_import_gear_assignment() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    affected uuid[];
    owner_id uuid;
    act_id uuid;
    primary_changed boolean;
BEGIN
    IF TG_OP = 'DELETE' THEN
        owner_id := OLD.user_id;
        act_id := OLD.activity_id;
        primary_changed := OLD.role_key = 'primary';
    ELSE
        owner_id := NEW.user_id;
        act_id := NEW.activity_id;
        primary_changed := NEW.role_key = 'primary' OR (TG_OP = 'UPDATE' AND OLD.role_key = 'primary');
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
CREATE TRIGGER register_import_gear_assignment
    AFTER INSERT OR UPDATE OF gear_id, role_key OR DELETE ON public.activity_gear_assignments
    FOR EACH ROW EXECUTE FUNCTION public.register_import_gear_assignment();

-- The next installation step compares both tables and the routines again.
DELETE FROM skadia_rules.applied WHERE rel IN ('activity_gear_assignments', 'workshop_accounts');
UPDATE skadia_rules.installation SET auxiliary = NULL;
