DO $rollback$
DECLARE
    request_role CONSTANT name := public.skadia_db_role('skadia_request');
    managed_names CONSTANT name[] := ARRAY['request_route_account', 'request_route_read'];
    marker CONSTANT text := 'Skadia route request reads v1: ';
    route_columns CONSTANT name[] := ARRAY['id', 'user_id', 'name', 'description', 'sport_type', 'sub_type',
        'is_electric', 'is_indoor', 'is_virtual', 'is_commute', 'difficulty', 'profile', 'geometry', 'waypoints',
        'segments', 'total_distance_m', 'total_elevation_gain', 'total_elevation_loss', 'estimated_time_min',
        'time_override', 'auto_tag', 'created_at', 'updated_at', 'elevation_profile', 'enrichment',
        'routing_engine', 'route_schema_version', 'version'];
    photo_columns CONSTANT name[] := ARRAY['id', 'route_id', 'user_id', 'file_id', 'file_hash', 'original_name',
        'width', 'height', 'sort_order', 'created_at'];
    request_oid oid;
    target regclass;
    is_photos boolean;
    baseline pg_catalog.pg_class%ROWTYPE;
    read_columns name[];
    col name;
    policy_shape jsonb;
    owned_acl jsonb;
    all_acl jsonb;
    receipt jsonb;
    saved_comment text;
BEGIN
    LOCK TABLE ONLY public.planned_routes, ONLY public.route_photos IN ACCESS EXCLUSIVE MODE;
    SELECT oid INTO request_oid FROM pg_catalog.pg_roles
    WHERE rolname = request_role AND NOT (rolcanlogin OR rolsuper OR rolbypassrls);
    IF request_oid IS NULL THEN
        RAISE EXCEPTION 'Cannot roll back route reads: incompatible request role'
            USING HINT = 'The request role must exist and must not log in, be a superuser or bypass row security. '
                || 'Correct the role before rolling back; nothing was changed.';
    END IF;
    -- Check both tables completely before changing either.
    FOREACH target IN ARRAY ARRAY['public.planned_routes'::regclass, 'public.route_photos'::regclass]
    LOOP
        is_photos := target = 'public.route_photos'::regclass;
        read_columns := CASE WHEN is_photos THEN photo_columns ELSE route_columns END;
        SELECT * INTO STRICT baseline FROM pg_catalog.pg_class WHERE oid = target;
        IF pg_catalog.pg_has_role(request_oid, baseline.relowner, 'USAGE') THEN
            RAISE EXCEPTION 'Cannot roll back route reads: request role has owner rights on %', target
                USING HINT = 'Remove the membership of the request role in the owner of this table '
                    || 'before rolling back; nothing was changed.';
        END IF;
        IF NOT baseline.relrowsecurity OR baseline.relforcerowsecurity THEN
            RAISE EXCEPTION 'Cannot roll back route reads: row security changed on %', target
                USING HINT = 'Row security must be enabled and not forced on this table, as the upgrade left it. '
                    || 'Restore that state before rolling back; nothing was changed.';
        END IF;
        IF is_photos AND NOT EXISTS (
            SELECT FROM public.skadia_previous_request_rls
            WHERE relation_name = baseline.relname AND NOT was_enabled
        ) THEN
            RAISE EXCEPTION 'Cannot roll back route reads: missing rollback state for %', target
                USING HINT = 'Restore the entry for this table in skadia_previous_request_rls with was_enabled = false '
                    || 'before rolling back; nothing was changed.';
        END IF;
        SELECT pg_catalog.obj_description(p.oid, 'pg_policy') INTO saved_comment
        FROM pg_catalog.pg_policy AS p WHERE p.polrelid = target AND p.polname = 'request_route_account';
        IF pg_catalog.left(saved_comment, pg_catalog.length(marker)) IS DISTINCT FROM marker THEN
            RAISE EXCEPTION 'Cannot roll back route reads: missing policy receipt on %', target
                USING HINT = 'Restore the comment on policy request_route_account of this table. '
                    || 'Or undo the migration by hand: drop the policies request_route_account and '
                    || 'request_route_read on planned_routes and route_photos, also under a new name, '
                    || 'revoke all grants of the request role on both tables, disable row security on '
                    || 'route_photos and delete the entry for route_photos from '
                    || 'skadia_previous_request_rls; nothing was changed.';
        END IF;
        BEGIN
            receipt := pg_catalog.substr(saved_comment, pg_catalog.length(marker) + 1)::jsonb;
        EXCEPTION WHEN invalid_text_representation THEN
            RAISE EXCEPTION 'Cannot roll back route reads: malformed policy receipt on %', target
                USING HINT = 'Restore the comment on policy request_route_account of this table. '
                    || 'Or undo the migration by hand: drop the policies request_route_account and '
                    || 'request_route_read on planned_routes and route_photos, also under a new name, '
                    || 'revoke all grants of the request role on both tables, disable row security on '
                    || 'route_photos and delete the entry for route_photos from '
                    || 'skadia_previous_request_rls; nothing was changed.';
        END;
        IF receipt->>'version' IS DISTINCT FROM '1' OR
           receipt->>'role' IS DISTINCT FROM request_role::text OR
           receipt->>'owner' IS DISTINCT FROM pg_catalog.pg_get_userbyid(baseline.relowner) THEN
            RAISE EXCEPTION 'Cannot roll back route reads: owner, role or receipt changed on %', target
                USING HINT = 'Restore the owner of this table and the request role the upgrade recorded. '
                    || 'Or undo the migration by hand: drop the policies request_route_account and '
                    || 'request_route_read on planned_routes and route_photos, also under a new name, '
                    || 'revoke all grants of the request role on both tables, disable row security on '
                    || 'route_photos and delete the entry for route_photos from '
                    || 'skadia_previous_request_rls; nothing was changed.';
        END IF;
        -- Deparse with a fixed search path, so the receipt does not depend on
        -- the session; the block leaves no lasting setting behind.
        BEGIN
            SET LOCAL search_path TO pg_catalog;
            SELECT pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(
                    p.polname, p.polcmd::text, p.polpermissive, p.polroles = ARRAY[request_oid],
                    pg_catalog.pg_get_expr(p.polqual, p.polrelid), pg_catalog.pg_get_expr(p.polwithcheck, p.polrelid)
                ) ORDER BY p.polname) INTO policy_shape
            FROM pg_catalog.pg_policy AS p WHERE p.polrelid = target AND p.polname = ANY(managed_names);
            RAISE SQLSTATE 'SKR38' USING MESSAGE = 'Restore route policy deparse search path';
        EXCEPTION WHEN SQLSTATE 'SKR38' THEN
            NULL;
        END;
        SELECT COALESCE(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(
                att.attname, pg_catalog.pg_get_userbyid(a.grantor), a.is_grantable
            ) ORDER BY att.attname, pg_catalog.pg_get_userbyid(a.grantor)), '[]'::jsonb) INTO owned_acl
        FROM pg_catalog.pg_attribute AS att
        CROSS JOIN LATERAL pg_catalog.aclexplode(att.attacl) AS a
        WHERE att.attrelid = target AND att.attnum > 0 AND NOT att.attisdropped
          AND att.attname = ANY(read_columns) AND a.grantee = request_oid AND a.privilege_type = 'SELECT';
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
        IF policy_shape IS DISTINCT FROM receipt->'policies' OR EXISTS (
            SELECT FROM pg_catalog.pg_policy AS p
            WHERE p.polrelid = target AND p.polname = 'request_route_read'
              AND pg_catalog.obj_description(p.oid, 'pg_policy') IS NOT NULL
        ) THEN
            RAISE EXCEPTION 'Cannot roll back route reads: managed policies changed on %', target
                USING HINT = 'Restore the policies request_route_account and request_route_read as the upgrade created '
                    || 'them: for the request role only, not for PUBLIC, and without a comment on '
                    || 'request_route_read; nothing was changed.';
        END IF;
        IF owned_acl IS DISTINCT FROM receipt->'owned_acl' THEN
            RAISE EXCEPTION 'Cannot roll back route reads: installed column grants changed on %', target
                USING HINT = 'Restore the SELECT column grants of the request role as the upgrade created them '
                    || 'before rolling back; nothing was changed.';
        END IF;
        -- Disabling row security with a later policy or grant could expose
        -- rows. Refuse instead of deleting the independent change.
        IF is_photos AND (
            EXISTS (SELECT FROM pg_catalog.pg_policy
                    WHERE polrelid = target AND NOT (polname = ANY(managed_names))) OR
            all_acl IS DISTINCT FROM receipt->'installed_acl'
        ) THEN
            RAISE EXCEPTION 'Cannot roll back route reads: independent policies or grants changed on %', target
                USING HINT = 'Rolling back disables row security on this table. Drop the policies added since the '
                    || 'upgrade and restore the grants of other roles, also those of PUBLIC, as they were at the '
                    || 'upgrade before rolling back; nothing was changed.';
        END IF;
    END LOOP;

    FOREACH target IN ARRAY ARRAY['public.planned_routes'::regclass, 'public.route_photos'::regclass]
    LOOP
        is_photos := target = 'public.route_photos'::regclass;
        FOREACH col IN ARRAY CASE WHEN is_photos THEN photo_columns ELSE route_columns END LOOP
            -- No CASCADE: an unexpected dependency must abort the rollback.
            EXECUTE pg_catalog.format('REVOKE SELECT (%I) ON %s FROM %I', col, target, request_role);
        END LOOP;
        EXECUTE pg_catalog.format('DROP POLICY request_route_account ON %s', target);
        EXECUTE pg_catalog.format('DROP POLICY request_route_read ON %s', target);
    END LOOP;
    -- Routes keep the row security the reader roles had before.
    ALTER TABLE public.route_photos DISABLE ROW LEVEL SECURITY;
    DELETE FROM public.skadia_previous_request_rls WHERE relation_name = 'route_photos';
END
$rollback$;
