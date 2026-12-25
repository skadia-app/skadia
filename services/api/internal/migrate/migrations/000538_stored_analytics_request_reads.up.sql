-- Let the request role read the stored analytics and readiness columns used by
-- the eleven GET endpoints. Policies and grants of unrelated roles remain
-- untouched; any incompatible starting state affecting the request role is
-- refused atomically with a hint.
DO $install$
DECLARE
    request_role CONSTANT name := public.skadia_db_role('skadia_request');
    reader_role CONSTANT name := public.skadia_db_role('skadia_readonly');
    agent_role CONSTANT name := public.skadia_db_role('skadia_sql_agent');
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
    reader_oid oid;
    agent_oid oid;
    table_name name;
    target regclass;
    baseline pg_catalog.pg_class%ROWTYPE;
    read_columns name[];
    col name;
    policy_shape jsonb;
    owned_acl jsonb;
    receipt jsonb;
BEGIN
    LOCK TABLE ONLY public.analytics_cache,
        ONLY public.user_daily_features,
        ONLY public.user_readiness_preferences IN ACCESS EXCLUSIVE MODE;
    PERFORM pg_catalog.set_config('search_path', 'pg_catalog', true);

    SELECT oid INTO request_oid FROM pg_roles
    WHERE rolname = request_role AND NOT (rolcanlogin OR rolsuper OR rolbypassrls);
    SELECT oid INTO reader_oid FROM pg_roles WHERE rolname = reader_role;
    SELECT oid INTO agent_oid FROM pg_roles WHERE rolname = agent_role;
    IF request_oid IS NULL
       OR pg_has_role(request_oid, current_user, 'MEMBER')
       OR (reader_oid IS NOT NULL AND pg_has_role(request_oid, reader_oid, 'MEMBER'))
       OR (agent_oid IS NOT NULL AND pg_has_role(request_oid, agent_oid, 'MEMBER')) THEN
        RAISE EXCEPTION 'Cannot scope stored analytics reads: incompatible request role'
            USING HINT = 'Verify the installation request role attributes and memberships before upgrading; nothing was changed.';
    END IF;

    -- Preflight every table before mutating any of them.
    FOREACH table_name IN ARRAY targets LOOP
        target := format('public.%I', table_name)::regclass;
        SELECT COALESCE(array_agg(value::name), ARRAY[]::name[]) INTO read_columns
        FROM jsonb_array_elements_text(columns_by_table -> table_name::text);
        SELECT * INTO STRICT baseline FROM pg_class WHERE oid = target;

        IF pg_has_role(request_oid, baseline.relowner, 'USAGE') THEN
            RAISE EXCEPTION 'Cannot scope stored analytics reads: request role has owner rights on %', target
                USING HINT = 'Remove owner membership from the request role before upgrading; nothing was changed.';
        END IF;
        IF (SELECT count(*) FROM pg_attribute
            WHERE attrelid = target AND attnum > 0 AND NOT attisdropped AND attname = ANY(read_columns))
           <> cardinality(read_columns) THEN
            RAISE EXCEPTION 'Cannot scope stored analytics reads: columns changed on %', target
                USING HINT = 'Verify the expected columns on this table before upgrading; nothing was changed.';
        END IF;
        IF EXISTS (SELECT FROM pg_policy WHERE polrelid = target AND polname = ANY(managed_names)) THEN
            RAISE EXCEPTION 'Cannot scope stored analytics reads: conflicting policy name on %', target
                USING HINT = 'Remove conflicting managed policy names before upgrading; nothing was changed.';
        END IF;
        -- Expected starting state per table:
        --   analytics_cache: row security enabled, FORCE off; Skadia's existing
        --     policies target only the reader and SQL-agent roles, none apply to
        --     the request role, and the request role holds no privileges.
        --   user_daily_features: row security enabled, FORCE off; Skadia's
        --     existing policies target only the reader and SQL-agent roles, none
        --     apply to the request role, and the request role holds no privileges.
        --   user_readiness_preferences: row security enabled, FORCE off; Skadia's
        --     existing policies target only the reader and SQL-agent roles, none
        --     apply to the request role, and the request role holds no privileges.
        IF NOT baseline.relrowsecurity OR baseline.relforcerowsecurity THEN
            RAISE EXCEPTION 'Cannot scope stored analytics reads: unexpected row security state on %', target
                USING HINT = 'Review the row security and FORCE settings of this table before upgrading; nothing was changed.';
        END IF;
        -- A new permissive policy would OR into an operator's existing rule for
        -- the request role (direct, PUBLIC or inherited), whether permissive or restrictive.
        IF EXISTS (
            SELECT FROM pg_policy p
            WHERE p.polrelid = target AND EXISTS (
                SELECT FROM unnest(p.polroles) AS applies(role_oid)
                WHERE CASE WHEN applies.role_oid = 0 THEN true
                           ELSE pg_has_role(request_oid, applies.role_oid, 'USAGE') END
            )
        ) THEN
            RAISE EXCEPTION 'Cannot scope stored analytics reads: existing policy for the request role on %', target
                USING HINT = 'Review policies applying to the request role or PUBLIC on this table before upgrading; nothing was changed.';
        END IF;
        IF has_any_column_privilege(request_oid, target, 'SELECT')
           OR EXISTS (SELECT FROM aclexplode(baseline.relacl) a WHERE a.grantee = request_oid)
           OR EXISTS (
               SELECT FROM pg_attribute att
               CROSS JOIN LATERAL aclexplode(att.attacl) a
               WHERE att.attrelid = target AND att.attnum > 0 AND NOT att.attisdropped AND a.grantee = request_oid
           ) THEN
            RAISE EXCEPTION 'Cannot scope stored analytics reads: existing request grant on %', target
                USING HINT = 'Review existing privileges of the request role and PUBLIC on this table before upgrading; nothing was changed.';
        END IF;
        -- A non-owner reader that inherits the request role would have its own
        -- reads filtered by the restrictive account policy.
        IF EXISTS (
            SELECT FROM pg_roles r
            WHERE r.oid NOT IN (request_oid, baseline.relowner)
              AND NOT (r.rolsuper OR r.rolbypassrls)
              AND NOT pg_has_role(r.oid, baseline.relowner, 'USAGE')
              AND pg_has_role(r.oid, request_oid, 'USAGE')
              AND has_any_column_privilege(r.oid, target, 'SELECT')
              AND EXISTS (
                  SELECT FROM pg_policy p
                  WHERE p.polrelid = target AND p.polpermissive AND p.polcmd IN ('r', '*')
                    AND EXISTS (
                        SELECT FROM unnest(p.polroles) AS applies(role_oid)
                        WHERE CASE WHEN applies.role_oid = 0 THEN true
                                   ELSE pg_has_role(r.oid, applies.role_oid, 'USAGE') END
                    )
              )
        ) THEN
            RAISE EXCEPTION 'Cannot scope stored analytics reads: a role with a read policy on % inherits the request role', target
                USING HINT = 'Separate that role from the request role before upgrading; nothing was changed.';
        END IF;
    END LOOP;

    -- Install both policies (restrictive account rule + permissive read rule),
    -- exact column grants and the policy-comment rollback receipt on each table.
    FOREACH table_name IN ARRAY targets LOOP
        target := format('public.%I', table_name)::regclass;
        SELECT COALESCE(array_agg(value::name), ARRAY[]::name[]) INTO read_columns
        FROM jsonb_array_elements_text(columns_by_table -> table_name::text);
        SELECT * INTO STRICT baseline FROM pg_class WHERE oid = target;

        EXECUTE format(
            'CREATE POLICY request_stored_analytics_account ON %s AS RESTRICTIVE FOR SELECT TO %I USING (
                 user_id = NULLIF(pg_catalog.current_setting(''app.current_user_id'', true), '''')::uuid
             )', target, request_role);
        EXECUTE format(
            'CREATE POLICY request_stored_analytics_read ON %s FOR SELECT TO %I USING (true)',
            target, request_role);
        FOREACH col IN ARRAY read_columns LOOP
            EXECUTE format('GRANT SELECT (%I) ON %s TO %I', col, target, request_role);
        END LOOP;

        SELECT jsonb_agg(jsonb_build_array(
            p.polname, p.polcmd::text, p.polpermissive, p.polroles = ARRAY[request_oid],
            pg_get_expr(p.polqual, p.polrelid), pg_get_expr(p.polwithcheck, p.polrelid)
        ) ORDER BY p.polname) INTO policy_shape
        FROM pg_policy p WHERE p.polrelid = target AND p.polname = ANY(managed_names);

        SELECT COALESCE(jsonb_agg(jsonb_build_array(
            att.attname, pg_get_userbyid(a.grantor), a.is_grantable
        ) ORDER BY att.attname, pg_get_userbyid(a.grantor)), '[]'::jsonb) INTO owned_acl
        FROM pg_attribute att
        CROSS JOIN LATERAL aclexplode(att.attacl) a
        WHERE att.attrelid = target AND att.attnum > 0 AND NOT att.attisdropped
          AND att.attname = ANY(read_columns) AND a.grantee = request_oid AND a.privilege_type = 'SELECT';
        IF jsonb_array_length(owned_acl) <> cardinality(read_columns) OR EXISTS (
            SELECT FROM jsonb_array_elements(owned_acl) item
            WHERE item->>1 IS DISTINCT FROM pg_get_userbyid(baseline.relowner)
               OR item->>2 IS DISTINCT FROM 'false'
        ) THEN
            RAISE EXCEPTION 'Cannot scope stored analytics reads: unexpected grant ownership on %', target
                USING HINT = 'Verify table ownership and default privileges before upgrading; nothing was changed.';
        END IF;

        receipt := jsonb_build_object(
            'version', 1,
            'role', request_role,
            'owner', pg_get_userbyid(baseline.relowner),
            'policies', policy_shape,
            'owned_acl', owned_acl
        );
        -- Names, not catalog OIDs, keep this receipt valid across dump/restore.
        EXECUTE format('COMMENT ON POLICY request_stored_analytics_account ON %s IS %L',
                       target, marker || receipt::text);
    END LOOP;

    PERFORM set_config('search_path', previous_search_path, true);
END
$install$;
