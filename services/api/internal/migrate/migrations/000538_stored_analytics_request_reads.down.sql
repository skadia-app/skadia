DO $rollback$
DECLARE
    request_role CONSTANT name := public.skadia_db_role('skadia_request');
    targets CONSTANT name[] := ARRAY['analytics_cache', 'user_daily_features', 'user_readiness_preferences'];
    managed_names CONSTANT name[] := ARRAY['request_stored_analytics_account', 'request_stored_analytics_read'];
    marker CONSTANT text := 'Skadia stored analytics request reads v1: ';
    columns_by_table CONSTANT jsonb := '{
        "analytics_cache": ["user_id", "cache_key", "computed_at", "expires_at", "data"],
        "user_daily_features": ["user_id", "activity_id", "feature_key", "value_num", "value_json"],
        "user_readiness_preferences": ["user_id", "preferred_source", "updated_at"]
    }'::jsonb;
    previous_search_path CONSTANT text := pg_catalog.current_setting('search_path');
    request_oid oid;
    table_name name;
    target regclass;
    baseline pg_catalog.pg_class%ROWTYPE;
    read_columns name[];
    col name;
    saved_comment text;
    receipt jsonb;
    policy_shape jsonb;
    owned_acl jsonb;
BEGIN
    LOCK TABLE ONLY public.analytics_cache,
        ONLY public.user_daily_features,
        ONLY public.user_readiness_preferences IN ACCESS EXCLUSIVE MODE;
    PERFORM pg_catalog.set_config('search_path', 'pg_catalog', true);

    SELECT oid INTO request_oid FROM pg_roles
    WHERE rolname = request_role AND NOT (rolcanlogin OR rolsuper OR rolbypassrls);
    IF request_oid IS NULL THEN
        RAISE EXCEPTION 'Cannot roll back stored analytics reads: incompatible request role'
            USING HINT = 'Verify the installation request role attributes before rolling back; nothing was changed.';
    END IF;

    -- Validate all three tables before mutating any of them.
    FOREACH table_name IN ARRAY targets LOOP
        target := format('public.%I', table_name)::regclass;
        SELECT COALESCE(array_agg(value::name), ARRAY[]::name[]) INTO read_columns
        FROM jsonb_array_elements_text(columns_by_table -> table_name::text);
        SELECT * INTO STRICT baseline FROM pg_class WHERE oid = target;

        IF pg_has_role(request_oid, baseline.relowner, 'USAGE') THEN
            RAISE EXCEPTION 'Cannot roll back stored analytics reads: request role has owner rights on %', target
                USING HINT = 'Remove owner membership from the request role before rolling back; nothing was changed.';
        END IF;
        IF NOT baseline.relrowsecurity OR baseline.relforcerowsecurity THEN
            RAISE EXCEPTION 'Cannot roll back stored analytics reads: row security changed on %', target
                USING HINT = 'Review the row security and FORCE settings of this table before rolling back; nothing was changed.';
        END IF;
        SELECT obj_description(p.oid, 'pg_policy') INTO saved_comment
        FROM pg_policy p WHERE p.polrelid = target AND p.polname = 'request_stored_analytics_account';
        IF left(saved_comment, length(marker)) IS DISTINCT FROM marker THEN
            RAISE EXCEPTION 'Cannot roll back stored analytics reads: missing policy receipt on %', target
                USING HINT = 'Restore the policy comment receipt from backup or remove the managed policies and grants manually before rolling back; nothing was changed.';
        END IF;
        BEGIN
            receipt := substr(saved_comment, length(marker) + 1)::jsonb;
        EXCEPTION WHEN invalid_text_representation THEN
            RAISE EXCEPTION 'Cannot roll back stored analytics reads: malformed policy receipt on %', target
                USING HINT = 'Restore the policy comment receipt from backup or remove the managed policies and grants manually before rolling back; nothing was changed.';
        END;
        IF receipt->>'version' IS DISTINCT FROM '1'
           OR receipt->>'role' IS DISTINCT FROM request_role::text
           OR receipt->>'owner' IS DISTINCT FROM pg_get_userbyid(baseline.relowner) THEN
            RAISE EXCEPTION 'Cannot roll back stored analytics reads: owner, role or receipt changed on %', target
                USING HINT = 'Verify the table owner, request role and policy receipt before rolling back; nothing was changed.';
        END IF;

        SELECT jsonb_agg(jsonb_build_array(
            p.polname, p.polcmd::text, p.polpermissive, p.polroles = ARRAY[request_oid],
            pg_get_expr(p.polqual, p.polrelid), pg_get_expr(p.polwithcheck, p.polrelid)
        ) ORDER BY p.polname) INTO policy_shape
        FROM pg_policy p WHERE p.polrelid = target AND p.polname = ANY(managed_names);
        IF policy_shape IS DISTINCT FROM receipt->'policies' OR EXISTS (
            SELECT FROM pg_policy p
            WHERE p.polrelid = target AND p.polname = 'request_stored_analytics_read'
              AND obj_description(p.oid, 'pg_policy') IS NOT NULL
        ) THEN
            RAISE EXCEPTION 'Cannot roll back stored analytics reads: managed policies changed on %', target
                USING HINT = 'Review manual changes to the managed policies on this table before rolling back; nothing was changed.';
        END IF;

        SELECT COALESCE(jsonb_agg(jsonb_build_array(
            att.attname, pg_get_userbyid(a.grantor), a.is_grantable
        ) ORDER BY att.attname, pg_get_userbyid(a.grantor)), '[]'::jsonb) INTO owned_acl
        FROM pg_attribute att
        CROSS JOIN LATERAL aclexplode(att.attacl) a
        WHERE att.attrelid = target AND att.attnum > 0 AND NOT att.attisdropped
          AND att.attname = ANY(read_columns) AND a.grantee = request_oid AND a.privilege_type = 'SELECT';
        IF owned_acl IS DISTINCT FROM receipt->'owned_acl' THEN
            RAISE EXCEPTION 'Cannot roll back stored analytics reads: installed column grants changed on %', target
                USING HINT = 'Review manual changes to the request role column grants on this table before rolling back; nothing was changed.';
        END IF;
    END LOOP;

    -- All three tables passed preflight; revoke only owned grants and drop managed policies.
    -- Row security stays enabled and third-party grants/policies remain intact.
    FOREACH table_name IN ARRAY targets LOOP
        target := format('public.%I', table_name)::regclass;
        SELECT COALESCE(array_agg(value::name), ARRAY[]::name[]) INTO read_columns
        FROM jsonb_array_elements_text(columns_by_table -> table_name::text);
        FOREACH col IN ARRAY read_columns LOOP
            -- No CASCADE: an unexpected dependency must abort the rollback.
            EXECUTE format('REVOKE SELECT (%I) ON %s FROM %I', col, target, request_role);
        END LOOP;
        EXECUTE format('DROP POLICY request_stored_analytics_account ON %s', target);
        EXECUTE format('DROP POLICY request_stored_analytics_read ON %s', target);
    END LOOP;

    PERFORM set_config('search_path', previous_search_path, true);
END
$rollback$;
