DO $rollback$
DECLARE
    request_role CONSTANT name := public.skadia_db_role('skadia_request');
    managed_names CONSTANT name[] := ARRAY['request_health_account', 'request_health_read'];
    marker CONSTANT text := 'Skadia health request reads v1: ';
    hrv CONSTANT regprocedure := 'public.health_hrv_days(uuid,date,date,text,timestamptz)'::regprocedure;
    targets CONSTANT name[] := ARRAY['health_blood_pressure', 'health_daily_summary', 'health_fitness_age',
        'health_hrv_night_values', 'health_readiness_scores', 'health_sleep', 'health_snapshots',
        'health_spo2_snapshots', 'health_stress_snapshots', 'health_training_load', 'health_weight_entries'];
    request_oid oid;
    table_name name;
    target regclass;
    baseline pg_catalog.pg_class%ROWTYPE;
    item jsonb;
    policy_shape jsonb;
    owned_acl jsonb;
    all_acl jsonb;
    receipt jsonb;
    receipts jsonb := '{}';
    saved_comment text;
    via_public boolean;
BEGIN
    -- Like the upgrade: a wait for one of these locks ends before the server
    -- looks for deadlocks.
    PERFORM pg_catalog.set_config('lock_timeout', '500ms', true);
    LOCK TABLE ONLY public.health_blood_pressure, ONLY public.health_daily_summary,
        ONLY public.health_fitness_age, ONLY public.health_hrv_night_values,
        ONLY public.health_readiness_scores, ONLY public.health_sleep, ONLY public.health_snapshots,
        ONLY public.health_spo2_snapshots, ONLY public.health_stress_snapshots,
        ONLY public.health_training_load, ONLY public.health_weight_entries IN ACCESS EXCLUSIVE MODE;
    SELECT oid INTO request_oid FROM pg_catalog.pg_roles
    WHERE rolname = request_role AND NOT (rolcanlogin OR rolsuper OR rolbypassrls);
    IF request_oid IS NULL THEN
        RAISE EXCEPTION 'Cannot roll back health reads: incompatible request role'
            USING HINT = 'The request role must exist without LOGIN, SUPERUSER and BYPASSRLS. '
            'Restore that before rolling back; nothing was changed.';
    END IF;
    -- Check every table and the function completely before changing anything.
    FOREACH table_name IN ARRAY targets LOOP
        target := pg_catalog.format('public.%I', table_name)::regclass;
        SELECT * INTO STRICT baseline FROM pg_catalog.pg_class WHERE oid = target;
        IF pg_catalog.pg_has_role(request_oid, baseline.relowner, 'USAGE') THEN
            RAISE EXCEPTION 'Cannot roll back health reads: request role has owner rights on %', target
                USING HINT = 'Remove the request role from the owner of this table before rolling back; '
                    'nothing was changed.';
        END IF;
        IF NOT baseline.relrowsecurity OR baseline.relforcerowsecurity THEN
            RAISE EXCEPTION 'Cannot roll back health reads: row security changed on %', target
                USING HINT = 'Keep the existing protections in place. Review this table''s row security '
                    'configuration and obtain a supported rollback plan before retrying; nothing was changed.';
        END IF;
        SELECT pg_catalog.obj_description(p.oid, 'pg_policy') INTO saved_comment
        FROM pg_catalog.pg_policy AS p WHERE p.polrelid = target AND p.polname = 'request_health_account';
        IF pg_catalog.left(saved_comment, pg_catalog.length(marker)) IS DISTINCT FROM marker THEN
            RAISE EXCEPTION 'Cannot roll back health reads: missing policy receipt on %', target
                USING HINT = 'The comment on the policy request_health_account of this table was removed. '
                    'Remove the health request policies and grants by hand; nothing was changed.';
        END IF;
        BEGIN
            receipt := pg_catalog.substr(saved_comment, pg_catalog.length(marker) + 1)::jsonb;
        EXCEPTION WHEN invalid_text_representation THEN
            RAISE EXCEPTION 'Cannot roll back health reads: malformed policy receipt on %', target
                USING HINT = 'The comment on the policy request_health_account of this table was edited. '
                    'Remove the health request policies and grants by hand; nothing was changed.';
        END;
        IF receipt->>'version' IS DISTINCT FROM '1' OR
           receipt->>'role' IS DISTINCT FROM request_role::text OR
           receipt->>'owner' IS DISTINCT FROM pg_catalog.pg_get_userbyid(baseline.relowner) OR
           pg_catalog.jsonb_typeof(receipt->'enabled_rls') IS DISTINCT FROM 'boolean' THEN
            RAISE EXCEPTION 'Cannot roll back health reads: owner, role or receipt changed on %', target
                USING HINT = 'The table owner, the request role or the comment on the policy request_health_account '
                    'differs from the upgrade. Restore it before rolling back; nothing was changed.';
        END IF;
        IF (receipt->'enabled_rls')::boolean AND NOT EXISTS (
            SELECT FROM public.skadia_previous_request_rls
            WHERE relation_name = baseline.relname AND NOT was_enabled
        ) THEN
            RAISE EXCEPTION 'Cannot roll back health reads: missing rollback state for %', target
                USING HINT = 'The row for this table in skadia_previous_request_rls was removed or changed. '
                    'Restore it (was_enabled = false) before rolling back; nothing was changed.';
        END IF;
        -- Deparse with the fixed search path of the installation.
        BEGIN
            SET LOCAL search_path TO pg_catalog;
            SELECT pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(
                    p.polname, p.polcmd::text, p.polpermissive, p.polroles = ARRAY[request_oid],
                    pg_catalog.pg_get_expr(p.polqual, p.polrelid), pg_catalog.pg_get_expr(p.polwithcheck, p.polrelid)
                ) ORDER BY p.polname) INTO policy_shape
            FROM pg_catalog.pg_policy AS p WHERE p.polrelid = target AND p.polname = ANY(managed_names);
            RAISE SQLSTATE 'SKH38' USING MESSAGE = 'Restore health policy deparse search path';
        EXCEPTION WHEN SQLSTATE 'SKH38' THEN
            NULL;
        END;
        SELECT EXISTS (
            SELECT FROM pg_catalog.pg_policy AS p
            WHERE p.polrelid = target AND p.polname = ANY(managed_names) AND 0 = ANY(p.polroles)
        ) INTO via_public;
        IF policy_shape IS DISTINCT FROM receipt->'policies' OR EXISTS (
            SELECT FROM pg_catalog.pg_policy AS p
            WHERE p.polrelid = target AND p.polname = 'request_health_read'
              AND pg_catalog.obj_description(p.oid, 'pg_policy') IS NOT NULL
        ) THEN
            RAISE EXCEPTION 'Cannot roll back health reads: managed policies changed on %', target
                USING HINT = 'Restore the policies request_health_account and request_health_read as the '
                    'upgrade created them'
                    || CASE WHEN via_public THEN ' (one of them was given to PUBLIC)' ELSE '' END
                    || ' before rolling back; nothing was changed.';
        END IF;
        SELECT COALESCE(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(
                att.attname, a.privilege_type, pg_catalog.pg_get_userbyid(a.grantor), a.is_grantable
            ) ORDER BY att.attname, a.privilege_type, pg_catalog.pg_get_userbyid(a.grantor)), '[]'::jsonb)
        INTO owned_acl
        FROM pg_catalog.pg_attribute AS att
        CROSS JOIN LATERAL pg_catalog.aclexplode(att.attacl) AS a
        WHERE att.attrelid = target AND att.attnum > 0 AND NOT att.attisdropped AND a.grantee = request_oid;
        IF owned_acl IS DISTINCT FROM receipt->'owned_acl' OR EXISTS (
            SELECT FROM pg_catalog.aclexplode(baseline.relacl) AS a WHERE a.grantee = request_oid
        ) THEN
            RAISE EXCEPTION 'Cannot roll back health reads: request grants changed on %', target
                USING HINT = 'Restore the column grants of the request role as the upgrade created them before '
                    'rolling back; nothing was changed.';
        END IF;
        -- Disabling row security with a later policy or grant could expose
        -- rows. Refuse instead of deleting the independent change. Where row
        -- security stays on, rights and rules of other roles are not checked.
        IF (receipt->'enabled_rls')::boolean THEN
            SELECT pg_catalog.jsonb_build_object(
                'table', COALESCE((
                    SELECT pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(
                        pg_catalog.pg_get_userbyid(a.grantor),
                        CASE WHEN a.grantee = 0 THEN 'PUBLIC' ELSE pg_catalog.pg_get_userbyid(a.grantee) END,
                        a.privilege_type, a.is_grantable
                    ) ORDER BY pg_catalog.pg_get_userbyid(a.grantor),
                        CASE WHEN a.grantee = 0 THEN 'PUBLIC' ELSE pg_catalog.pg_get_userbyid(a.grantee) END,
                        a.privilege_type)
                    FROM pg_catalog.aclexplode(COALESCE(c.relacl, pg_catalog.acldefault('r', c.relowner))) AS a
                ), '[]'::jsonb),
                'columns', COALESCE((
                    SELECT pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(
                        att.attname, pg_catalog.pg_get_userbyid(a.grantor),
                        CASE WHEN a.grantee = 0 THEN 'PUBLIC' ELSE pg_catalog.pg_get_userbyid(a.grantee) END,
                        a.privilege_type, a.is_grantable
                    ) ORDER BY att.attname, pg_catalog.pg_get_userbyid(a.grantor),
                        CASE WHEN a.grantee = 0 THEN 'PUBLIC' ELSE pg_catalog.pg_get_userbyid(a.grantee) END,
                        a.privilege_type)
                    FROM pg_catalog.pg_attribute AS att
                    CROSS JOIN LATERAL pg_catalog.aclexplode(att.attacl) AS a
                    WHERE att.attrelid = target AND att.attnum > 0 AND NOT att.attisdropped
                ), '[]'::jsonb)
            ) INTO all_acl
            FROM pg_catalog.pg_class AS c WHERE c.oid = target;
            SELECT EXISTS (
                SELECT FROM pg_catalog.pg_policy WHERE polrelid = target AND 0 = ANY(polroles)
            ) OR EXISTS (
                SELECT FROM pg_catalog.aclexplode(baseline.relacl) AS a WHERE a.grantee = 0
            ) OR EXISTS (
                SELECT FROM pg_catalog.pg_attribute AS att
                CROSS JOIN LATERAL pg_catalog.aclexplode(att.attacl) AS a
                WHERE att.attrelid = target AND att.attnum > 0 AND NOT att.attisdropped AND a.grantee = 0
            ) INTO via_public;
            IF all_acl IS DISTINCT FROM receipt->'installed_acl' OR EXISTS (
                SELECT FROM pg_catalog.pg_policy WHERE polrelid = target AND NOT (polname = ANY(managed_names))
            ) THEN
                RAISE EXCEPTION 'Cannot roll back health reads: independent policies or grants added on %', target
                    USING HINT = 'The rollback turns row security off on this table, which would open it to those roles'
                        || CASE WHEN via_public THEN ' (PUBLIC is among them)' ELSE '' END
                        || '. Remove the policies and grants added since the upgrade first; nothing was changed.';
            END IF;
        END IF;
        receipts := receipts || pg_catalog.jsonb_build_object(table_name, receipt);
    END LOOP;
    IF (
        SELECT pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(
            a.privilege_type, a.grantor = p.proowner, a.is_grantable))
        FROM pg_catalog.pg_proc AS p
        CROSS JOIN LATERAL pg_catalog.aclexplode(p.proacl) AS a
        WHERE p.oid = hrv AND a.grantee = request_oid
    ) IS DISTINCT FROM '[["EXECUTE", true, false]]'::jsonb THEN
        RAISE EXCEPTION 'Cannot roll back health reads: request grant changed on %', hrv
            USING HINT = 'Restore EXECUTE on this function for the request role, granted by its owner and without '
            'grant option, before rolling back; nothing was changed.';
    END IF;

    FOREACH table_name IN ARRAY targets LOOP
        target := pg_catalog.format('public.%I', table_name)::regclass;
        receipt := receipts -> table_name::text;
        FOR item IN SELECT g FROM pg_catalog.jsonb_array_elements(receipt->'owned_acl') AS g LOOP
            -- No CASCADE: an unexpected dependency must abort the rollback.
            EXECUTE pg_catalog.format('REVOKE SELECT (%I) ON %s FROM %I', item->>0, target, request_role);
        END LOOP;
        EXECUTE pg_catalog.format('DROP POLICY request_health_account ON %s', target);
        EXECUTE pg_catalog.format('DROP POLICY request_health_read ON %s', target);
        -- The other tables keep the row security the reader roles had before.
        IF (receipt->'enabled_rls')::boolean THEN
            EXECUTE pg_catalog.format('ALTER TABLE %s DISABLE ROW LEVEL SECURITY', target);
            DELETE FROM public.skadia_previous_request_rls WHERE relation_name = table_name;
        END IF;
    END LOOP;
    EXECUTE pg_catalog.format('REVOKE EXECUTE ON FUNCTION %s FROM %I', hrv, request_role);
END
$rollback$;
