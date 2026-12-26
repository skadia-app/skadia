-- Remove the restrictive account rules again and return the rule function to
-- its earlier form. Only the rules this migration added are dropped, and only
-- as it left them. Anything else is refused before the first change.
DO $rollback$
DECLARE
    request_role CONSTANT name := public.skadia_db_role('skadia_request');
    marker CONSTANT text := 'Skadia request account scope v1: ';
    refusal CONSTANT text := 'Cannot roll back the request account rules: ';
    request_oid oid;
    added jsonb;
    entry record;
    caller_path text;
BEGIN
    SELECT oid INTO request_oid FROM pg_catalog.pg_roles WHERE rolname = request_role;
    IF request_oid IS NULL THEN
        RAISE EXCEPTION '%the request role is missing', refusal
            USING ERRCODE = '0A000', HINT = 'Create the role again before rolling back. Nothing was changed.';
    END IF;
    FOR entry IN
        SELECT c.relname FROM pg_catalog.pg_policy AS p
        JOIN pg_catalog.pg_class AS c ON c.oid = p.polrelid
        WHERE c.relnamespace = 'public'::pg_catalog.regnamespace AND p.polname = 'request_account_scope'
        ORDER BY c.relname
    LOOP
        EXECUTE pg_catalog.format('LOCK TABLE ONLY public.%I IN ACCESS EXCLUSIVE MODE', entry.relname);
    END LOOP;

    -- Read the rules the way the upgrade noted them: with a fixed search path.
    caller_path := pg_catalog.current_setting('search_path');
    PERFORM pg_catalog.set_config('search_path', 'pg_catalog', true);
    SELECT COALESCE(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_object('relation', c.relname, 'intact',
               pg_catalog.obj_description(p.oid, 'pg_policy') = marker || pg_catalog.jsonb_build_array(
                   p.polpermissive, p.polcmd::text, p.polroles = ARRAY[request_oid],
                   pg_catalog.pg_get_expr(p.polqual, p.polrelid), pg_catalog.pg_get_expr(p.polwithcheck, p.polrelid))::text)
               ORDER BY c.relname), '[]'::jsonb)
    INTO added
    FROM pg_catalog.pg_policy AS p
    JOIN pg_catalog.pg_class AS c ON c.oid = p.polrelid
    WHERE c.relnamespace = 'public'::pg_catalog.regnamespace AND p.polname = 'request_account_scope'
      AND pg_catalog.left(pg_catalog.obj_description(p.oid, 'pg_policy'), pg_catalog.length(marker)) = marker;
    PERFORM pg_catalog.set_config('search_path', caller_path, true);

    -- The upgrade added the rule to 48 tables.
    IF pg_catalog.jsonb_array_length(added) <> 48 THEN
        RAISE EXCEPTION '%found % of the 48 policies named request_account_scope that the upgrade added',
            refusal, pg_catalog.jsonb_array_length(added)
            USING ERRCODE = '0A000',
                  HINT = 'A policy was dropped, renamed or lost its comment. Restore it before rolling back. '
                      || 'Nothing was changed.';
    END IF;
    FOR entry IN
        SELECT item->>'relation' AS relation FROM pg_catalog.jsonb_array_elements(added) AS item
        WHERE (item->>'intact')::boolean IS NOT TRUE ORDER BY 1
    LOOP
        RAISE EXCEPTION '%policy request_account_scope on public.% was changed', refusal, entry.relation
            USING ERRCODE = '0A000',
                  HINT = 'Restore the policy as the upgrade left it before rolling back. Nothing was changed.';
    END LOOP;

    FOR entry IN SELECT item->>'relation' AS relation FROM pg_catalog.jsonb_array_elements(added) AS item
    LOOP
        EXECUTE pg_catalog.format('DROP POLICY request_account_scope ON public.%I', entry.relation);
    END LOOP;

    -- The body is kept as it was first installed, without further indentation.
CREATE OR REPLACE FUNCTION public.skadia_request_policy(target regclass, direct boolean, grant_crud boolean DEFAULT true)
RETURNS void
LANGUAGE plpgsql STRICT
SET search_path = pg_catalog
AS $policy$
DECLARE
    scoped name := public.skadia_db_role('skadia_request');
    predicate text;
    write_check text;
    fk record;
BEGIN
    -- Hold the same lock as ENABLE across the pre-state read and schema change.
    EXECUTE format('LOCK TABLE ONLY %s IN ACCESS EXCLUSIVE MODE', target);
    INSERT INTO public.skadia_previous_request_rls (relation_name, was_enabled)
    SELECT c.relname, c.relrowsecurity
    FROM pg_class c
    WHERE c.oid = target AND c.relnamespace = 'public'::regnamespace;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'Cannot record request RLS state outside public: %', target;
    END IF;

    IF direct THEN
        predicate := $expr$user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid$expr$;
    ELSE
        predicate := 'activity_id IN (SELECT id FROM public.activities)';
    END IF;
    write_check := predicate;
    FOR fk IN
        SELECT a.attname AS col, k.confrelid::regclass AS parent
        FROM pg_constraint k
        JOIN pg_attribute a ON a.attrelid = k.conrelid AND a.attnum = k.conkey[1]
        WHERE k.contype = 'f' AND k.conrelid = target AND k.confrelid <> 'public.users'::regclass
          AND (grant_crud OR k.confrelid = 'public.activities'::regclass)
          AND (direct OR a.attname <> 'activity_id')
        ORDER BY a.attnum
    LOOP
        IF fk.parent = 'public.activities'::regclass THEN
            write_check := write_check || format(
                ' AND (%1$I IS NULL OR public.skadia_visible_activity(%1$I))', fk.col);
        ELSIF fk.parent IN ('public.activity_laps'::regclass, 'public.activity_segment_laps'::regclass) THEN
            write_check := write_check || format(
                ' AND (%1$I IS NULL OR %1$I IN (SELECT id FROM %2$s WHERE activity_id = %3$s.activity_id))',
                fk.col, fk.parent, target);
        ELSIF fk.parent IN ('public.devices'::regclass, 'public.gear'::regclass, 'public.tags'::regclass,
                            'public.workouts'::regclass, 'public.user_files'::regclass, 'public.user_privacy_zones'::regclass) THEN
            write_check := write_check || format(
                ' AND (%1$I IS NULL OR %1$I IN (SELECT id FROM %2$s))', fk.col, fk.parent);
        ELSE
            RAISE EXCEPTION 'Missing request ownership rule for %.% referencing %', target, fk.col, fk.parent;
        END IF;
    END LOOP;

    EXECUTE format('ALTER TABLE %s ENABLE ROW LEVEL SECURITY', target);
    EXECUTE format('CREATE POLICY request_account ON %s FOR ALL TO %I USING (%s) WITH CHECK (%s)',
                   target, scoped, predicate, write_check);
    IF grant_crud THEN
        EXECUTE format('GRANT SELECT, INSERT, UPDATE, DELETE ON %s TO %I', target, scoped);
    END IF;
END
$policy$;

    DROP FUNCTION public.skadia_request_account_scope(regclass, boolean, boolean);
    DROP FUNCTION public.skadia_request_conditions(regclass, boolean, boolean);
    DROP FUNCTION public.skadia_request_rule_gaps();
END
$rollback$;
