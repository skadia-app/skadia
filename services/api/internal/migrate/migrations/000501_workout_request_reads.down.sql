DO $rollback$
DECLARE
    scoped CONSTANT name := public.skadia_db_role('skadia_request');
    scoped_oid CONSTANT oid := scoped::regrole::oid;
    target regclass;
    columns_to_grant text[];
    column_name text;
    installed_shape text;
    saved_shape text;
    steps_was_enabled boolean;
    managed_names CONSTANT name[] := ARRAY['request_workout_read_account', 'request_workout_read'];
    policy_name name;
BEGIN
    LOCK TABLE ONLY public.workouts, ONLY public.workout_steps IN ACCESS EXCLUSIVE MODE;
    SELECT was_enabled INTO STRICT steps_was_enabled FROM public.skadia_previous_request_rls
    WHERE relation_name = 'workout_steps';
    IF (SELECT count(*) FROM pg_catalog.pg_policy
        WHERE polrelid IN ('public.workouts'::regclass, 'public.workout_steps'::regclass)
          AND polname = 'request_workout_read_account' AND NOT polpermissive
          AND polcmd = 'r' AND polroles = ARRAY[scoped_oid]) <> 2 THEN
        RAISE EXCEPTION 'Cannot roll back workout reads: installed policies do not match';
    END IF;
    -- Disabling RLS is safe only while this migration still owns every
    -- non-owner policy and privilege on a previously unprotected table.
    IF NOT steps_was_enabled AND (
        EXISTS (SELECT FROM pg_catalog.pg_class WHERE oid = 'public.workout_steps'::regclass
                AND (NOT relrowsecurity OR relforcerowsecurity)) OR
        EXISTS (SELECT FROM pg_catalog.pg_policy WHERE polrelid = 'public.workout_steps'::regclass
                AND polname <> ALL(managed_names)) OR
        EXISTS (
            SELECT FROM pg_catalog.pg_class AS c
            CROSS JOIN LATERAL pg_catalog.aclexplode(c.relacl) AS g
            WHERE c.oid = 'public.workout_steps'::regclass AND g.grantee <> c.relowner
        ) OR EXISTS (
            SELECT FROM pg_catalog.pg_class AS c
            JOIN pg_catalog.pg_attribute AS a ON a.attrelid = c.oid
            CROSS JOIN LATERAL pg_catalog.aclexplode(a.attacl) AS g
            WHERE c.oid = 'public.workout_steps'::regclass AND a.attnum > 0 AND NOT a.attisdropped
              AND g.grantee <> c.relowner
              AND NOT (g.grantee = scoped_oid AND g.grantor = c.relowner
                       AND g.privilege_type = 'SELECT' AND NOT g.is_grantable
                       AND a.attname = ANY(ARRAY['workout_id', 'message_index', 'step_name', 'notes', 'duration_type', 'duration_value', 'target_type', 'target_value', 'custom_target_low', 'custom_target_high', 'intensity', 'exercise_category', 'exercise_name', 'exercise_weight_kg', 'weight_display_unit', 'equipment', 'secondary_target_type', 'secondary_target_value', 'secondary_custom_target_low', 'secondary_custom_target_high']))
        )
    ) THEN
        RAISE EXCEPTION 'Cannot roll back workout reads: workout step row security configuration changed';
    END IF;
    FOREACH target IN ARRAY ARRAY['public.workouts'::regclass, 'public.workout_steps'::regclass]
    LOOP
        columns_to_grant := CASE WHEN target = 'public.workouts'::regclass THEN ARRAY['user_id', 'name', 'description', 'sport', 'sub_sport', 'capabilities', 'num_valid_steps', 'pool_length_m', 'pool_length_unit', 'source_hash', 'created_at']
                                 ELSE ARRAY['workout_id', 'message_index', 'step_name', 'notes', 'duration_type', 'duration_value', 'target_type', 'target_value', 'custom_target_low', 'custom_target_high', 'intensity', 'exercise_category', 'exercise_name', 'exercise_weight_kg', 'weight_display_unit', 'equipment', 'secondary_target_type', 'secondary_target_value', 'secondary_custom_target_low', 'secondary_custom_target_high'] END;
        -- These direct column grants were installed without grant option.
        -- Do not revoke an operator's later extension, even when RLS was
        -- already enabled before this migration.
        IF EXISTS (
            SELECT FROM pg_catalog.pg_attribute AS a
            CROSS JOIN LATERAL pg_catalog.aclexplode(a.attacl) AS g
            WHERE a.attrelid = target AND a.attname = ANY(columns_to_grant)
              AND g.grantee = scoped_oid AND g.privilege_type = 'SELECT' AND g.is_grantable
        ) THEN
            RAISE EXCEPTION 'Cannot roll back workout reads: installed column grant changed on %', target;
        END IF;
        SELECT pg_catalog.obj_description(oid, 'pg_policy') INTO STRICT saved_shape
        FROM pg_catalog.pg_policy WHERE polrelid = target AND polname = 'request_workout_read_account';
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
        IF saved_shape IS DISTINCT FROM ('Skadia scoped workout read policies: ' || installed_shape) THEN
            RAISE EXCEPTION 'Cannot roll back workout reads: policy definitions changed on %', target;
        END IF;
    END LOOP;
    FOREACH target IN ARRAY ARRAY['public.workouts'::regclass, 'public.workout_steps'::regclass]
    LOOP
        columns_to_grant := CASE WHEN target = 'public.workouts'::regclass THEN ARRAY['user_id', 'name', 'description', 'sport', 'sub_sport', 'capabilities', 'num_valid_steps', 'pool_length_m', 'pool_length_unit', 'source_hash', 'created_at']
                                 ELSE ARRAY['workout_id', 'message_index', 'step_name', 'notes', 'duration_type', 'duration_value', 'target_type', 'target_value', 'custom_target_low', 'custom_target_high', 'intensity', 'exercise_category', 'exercise_name', 'exercise_weight_kg', 'weight_display_unit', 'equipment', 'secondary_target_type', 'secondary_target_value', 'secondary_custom_target_low', 'secondary_custom_target_high'] END;
        FOREACH column_name IN ARRAY columns_to_grant LOOP
            EXECUTE format('REVOKE SELECT (%I) ON TABLE %s FROM %I', column_name, target, scoped);
        END LOOP;
        FOREACH policy_name IN ARRAY managed_names LOOP
            EXECUTE format('DROP POLICY IF EXISTS %I ON %s', policy_name, target);
        END LOOP;
    END LOOP;
    -- Do not modify the earlier workout RLS snapshot, SELECT(id) or write
    -- reference policies: activities still use them to validate workout_id.
    EXECUTE format('ALTER TABLE public.workout_steps %s ROW LEVEL SECURITY',
                   CASE WHEN steps_was_enabled THEN 'ENABLE' ELSE 'DISABLE' END);
    DELETE FROM public.skadia_previous_request_rls WHERE relation_name = 'workout_steps';
END
$rollback$;
