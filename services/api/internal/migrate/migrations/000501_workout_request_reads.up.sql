-- Add only the column reads needed by the two template endpoints. The
-- identifier grant and foreign-key policies installed earlier remain intact.
DO $install$
DECLARE
    scoped CONSTANT name := public.skadia_db_role('skadia_request');
    scoped_oid CONSTANT oid := scoped::regrole::oid;
    target regclass;
    baseline pg_catalog.pg_class%ROWTYPE;
    columns_to_grant text[];
    column_name text;
    owns_row text;
    installed_shape text;
    managed_names CONSTANT name[] := ARRAY['request_workout_read_account', 'request_workout_read'];
BEGIN
    LOCK TABLE ONLY public.workouts, ONLY public.workout_steps IN ACCESS EXCLUSIVE MODE;
    IF NOT EXISTS (SELECT FROM pg_catalog.pg_roles WHERE oid = scoped_oid AND NOT (rolsuper OR rolbypassrls)) THEN
        RAISE EXCEPTION 'Cannot scope workout reads: incompatible request role';
    END IF;
    IF NOT (SELECT relrowsecurity FROM pg_catalog.pg_class WHERE oid = 'public.workouts'::regclass)
       OR NOT EXISTS (SELECT FROM public.skadia_previous_request_rls WHERE relation_name = 'workouts') THEN
        RAISE EXCEPTION 'Cannot scope workout reads: existing workout request rules are required';
    END IF;
    IF NOT pg_catalog.has_column_privilege(scoped_oid, 'public.workouts'::regclass, 'id', 'SELECT') THEN
        RAISE EXCEPTION 'Cannot scope workout reads: existing workout identifier grant is required';
    END IF;
    IF NOT EXISTS (
        SELECT FROM pg_catalog.pg_policy AS p
        WHERE p.polrelid = 'public.workouts'::regclass AND p.polpermissive
          AND p.polcmd IN ('*', 'r') AND EXISTS (
            SELECT FROM unnest(p.polroles) AS applies(role_oid)
            WHERE CASE WHEN applies.role_oid = 0 THEN true
                       ELSE pg_catalog.pg_has_role(scoped_oid, applies.role_oid, 'USAGE') END
          )
    ) THEN
        RAISE EXCEPTION 'Cannot scope workout reads: existing workout read policy is required';
    END IF;
    FOREACH target IN ARRAY ARRAY['public.workouts'::regclass, 'public.workout_steps'::regclass]
    LOOP
        SELECT * INTO STRICT baseline FROM pg_catalog.pg_class WHERE oid = target;
        columns_to_grant := CASE WHEN target = 'public.workouts'::regclass THEN ARRAY['user_id', 'name', 'description', 'sport', 'sub_sport', 'capabilities', 'num_valid_steps', 'pool_length_m', 'pool_length_unit', 'source_hash', 'created_at']
                                 ELSE ARRAY['workout_id', 'message_index', 'step_name', 'notes', 'duration_type', 'duration_value', 'target_type', 'target_value', 'custom_target_low', 'custom_target_high', 'intensity', 'exercise_category', 'exercise_name', 'exercise_weight_kg', 'weight_display_unit', 'equipment', 'secondary_target_type', 'secondary_target_value', 'secondary_custom_target_low', 'secondary_custom_target_high'] END;
        IF pg_catalog.pg_has_role(scoped_oid, baseline.relowner, 'USAGE') THEN
            RAISE EXCEPTION 'Cannot scope workout reads: request role has owner rights on %', target;
        END IF;
        IF EXISTS (
            SELECT FROM pg_catalog.aclexplode(baseline.relacl) AS g
            WHERE g.grantee = scoped_oid AND g.privilege_type = 'SELECT'
        ) OR EXISTS (
            SELECT FROM pg_catalog.pg_attribute AS a
            CROSS JOIN LATERAL pg_catalog.aclexplode(a.attacl) AS g
            WHERE a.attrelid = target AND a.attname = ANY(columns_to_grant)
              AND g.grantee = scoped_oid AND g.privilege_type = 'SELECT'
        ) THEN
            RAISE EXCEPTION 'Cannot scope workout reads: overlapping direct request grant on %', target;
        END IF;
        IF NOT baseline.relrowsecurity AND (
            baseline.relforcerowsecurity OR EXISTS (SELECT FROM pg_catalog.pg_policy WHERE polrelid = target) OR
            EXISTS (
                SELECT FROM pg_catalog.aclexplode(baseline.relacl) AS g
                WHERE g.grantee <> baseline.relowner
            ) OR EXISTS (
                SELECT FROM pg_catalog.pg_attribute AS a
                CROSS JOIN LATERAL pg_catalog.aclexplode(a.attacl) AS g
                WHERE a.attrelid = target AND a.attnum > 0 AND NOT a.attisdropped
                  AND g.grantee <> baseline.relowner
            )
        ) THEN
            RAISE EXCEPTION 'Cannot scope workout reads: existing inactive row security configuration on %', target;
        END IF;
        IF EXISTS (SELECT FROM pg_catalog.pg_policy WHERE polrelid = target AND polname = ANY(managed_names)) THEN
            RAISE EXCEPTION 'Cannot scope workout reads: conflicting policy name on %', target;
        END IF;
        IF target = 'public.workout_steps'::regclass THEN
            INSERT INTO public.skadia_previous_request_rls (relation_name, was_enabled)
            VALUES (baseline.relname, baseline.relrowsecurity);
            owns_row := $condition$EXISTS (
                SELECT FROM public.workouts AS parent WHERE parent.id = workout_steps.workout_id
                AND parent.user_id = NULLIF(pg_catalog.current_setting('app.current_user_id', true), '')::uuid
            )$condition$;
        ELSE
            owns_row := $condition$user_id = NULLIF(pg_catalog.current_setting('app.current_user_id', true), '')::uuid$condition$;
        END IF;
        EXECUTE format('CREATE POLICY request_workout_read_account ON %s AS RESTRICTIVE FOR SELECT TO %I USING (%s)',
                       target, scoped, owns_row);
        -- Never OR a new permissive policy into an operator's existing rule.
        IF target = 'public.workout_steps'::regclass AND NOT EXISTS (
            SELECT FROM pg_catalog.pg_policy AS p
            WHERE p.polrelid = target AND p.polname <> 'request_workout_read_account'
              AND p.polcmd IN ('*', 'r') AND EXISTS (
                SELECT FROM unnest(p.polroles) AS applies(role_oid)
                WHERE CASE WHEN applies.role_oid = 0 THEN true
                           ELSE pg_catalog.pg_has_role(scoped_oid, applies.role_oid, 'USAGE') END
              )
        ) THEN
            EXECUTE format('CREATE POLICY request_workout_read ON %s FOR SELECT TO %I USING (true)', target, scoped);
        END IF;
        BEGIN
            SET LOCAL search_path TO pg_catalog;
            SELECT jsonb_agg(jsonb_build_array(
                p.polname, p.polpermissive, p.polcmd::text, p.polroles = ARRAY[scoped_oid],
                pg_get_expr(p.polqual, p.polrelid), pg_get_expr(p.polwithcheck, p.polrelid)
            ) ORDER BY p.polname)::text INTO installed_shape
            FROM pg_catalog.pg_policy AS p WHERE p.polrelid = target AND p.polname = ANY(managed_names);
            RAISE SQLSTATE 'SK462' USING MESSAGE = 'Restore policy deparse search path';
        EXCEPTION WHEN SQLSTATE 'SK462' THEN
            NULL;
        END;
        EXECUTE format('COMMENT ON POLICY request_workout_read_account ON %s IS %L', target,
                       'Skadia scoped workout read policies: ' || installed_shape);
        EXECUTE format('ALTER TABLE %s ENABLE ROW LEVEL SECURITY', target);
        FOREACH column_name IN ARRAY columns_to_grant LOOP
            EXECUTE format('GRANT SELECT (%I) ON TABLE %s TO %I', column_name, target, scoped);
        END LOOP;
    END LOOP;
END
$install$;
