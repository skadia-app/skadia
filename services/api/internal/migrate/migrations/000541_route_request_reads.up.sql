-- Let the request role read the route and route photo columns that an
-- account's own route responses use. Rules and grants of other roles stay as
-- they are; a starting state that cannot be kept intact is refused.
DO $install$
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
BEGIN
    LOCK TABLE ONLY public.planned_routes, ONLY public.route_photos IN ACCESS EXCLUSIVE MODE;
    SELECT oid INTO request_oid FROM pg_catalog.pg_roles
    WHERE rolname = request_role AND NOT (rolcanlogin OR rolsuper OR rolbypassrls);
    IF request_oid IS NULL THEN
        RAISE EXCEPTION 'Cannot scope route reads: incompatible request role'
            USING HINT = 'The request role must exist and must not log in, be a superuser or bypass row security. '
                || 'Correct the role before upgrading; nothing was changed.';
    END IF;
    FOREACH target IN ARRAY ARRAY['public.planned_routes'::regclass, 'public.route_photos'::regclass]
    LOOP
        is_photos := target = 'public.route_photos'::regclass;
        read_columns := CASE WHEN is_photos THEN photo_columns ELSE route_columns END;
        SELECT * INTO STRICT baseline FROM pg_catalog.pg_class WHERE oid = target;
        IF pg_catalog.pg_has_role(request_oid, baseline.relowner, 'USAGE') THEN
            RAISE EXCEPTION 'Cannot scope route reads: request role has owner rights on %', target
                USING HINT = 'Remove the membership of the request role in the owner of this table '
                    || 'before upgrading; nothing was changed.';
        END IF;
        IF (SELECT count(*) FROM pg_catalog.pg_attribute
            WHERE attrelid = target AND attnum > 0 AND NOT attisdropped AND attname = ANY(read_columns))
           <> pg_catalog.cardinality(read_columns) THEN
            RAISE EXCEPTION 'Cannot scope route reads: columns changed on %', target
                USING HINT = 'Restore the renamed or dropped columns of this table '
                    || 'before upgrading; nothing was changed.';
        END IF;
        IF EXISTS (SELECT FROM public.skadia_previous_request_rls WHERE relation_name = baseline.relname) OR
           EXISTS (SELECT FROM pg_catalog.pg_policy WHERE polrelid = target AND polname = ANY(managed_names)) THEN
            RAISE EXCEPTION 'Cannot scope route reads: conflicting rollback state or policy name on %', target
                USING HINT = 'Remove the entry for this table from skadia_previous_request_rls and rename '
                    || 'policies called request_route_account or request_route_read '
                    || 'before upgrading; nothing was changed.';
        END IF;
        -- Routes have had row security for the reader roles; photos have not.
        IF baseline.relforcerowsecurity OR baseline.relrowsecurity = is_photos THEN
            RAISE EXCEPTION 'Cannot scope route reads: unexpected row security state on %', target
                USING HINT = 'Row security must be enabled and not forced on planned_routes and disabled on '
                    || 'route_photos. Restore that state before upgrading; nothing was changed.';
        END IF;
        -- Enabling row security must not activate dormant policies or take
        -- rows away from another role that reads or writes them directly. A
        -- role that bypasses row security loses nothing, and a privilege
        -- that reaches no rows does not count.
        IF is_photos AND (
            EXISTS (SELECT FROM pg_catalog.pg_policy WHERE polrelid = target) OR
            EXISTS (
                SELECT FROM pg_catalog.aclexplode(baseline.relacl) AS a
                WHERE a.grantee <> baseline.relowner
                  AND a.privilege_type IN ('SELECT', 'INSERT', 'UPDATE', 'DELETE')
                  AND NOT EXISTS (SELECT FROM pg_catalog.pg_roles AS r
                                  WHERE r.oid = a.grantee AND (r.rolsuper OR r.rolbypassrls))
            ) OR EXISTS (
                SELECT FROM pg_catalog.pg_attribute AS att
                CROSS JOIN LATERAL pg_catalog.aclexplode(att.attacl) AS a
                WHERE att.attrelid = target AND att.attnum > 0 AND NOT att.attisdropped
                  AND a.grantee <> baseline.relowner
                  AND a.privilege_type IN ('SELECT', 'INSERT', 'UPDATE')
                  AND NOT EXISTS (SELECT FROM pg_catalog.pg_roles AS r
                                  WHERE r.oid = a.grantee AND (r.rolsuper OR r.rolbypassrls))
            )
        ) THEN
            RAISE EXCEPTION 'Cannot scope route reads: existing policies or grants for other roles on %', target
                USING HINT = 'Enabling row security would hide the rows of this table from roles that read or '
                    || 'write it directly, PUBLIC included. Drop the policies and revoke these grants, or '
                    || 'let such a role bypass row security, before upgrading; nothing was changed.';
        END IF;
        -- A new permissive policy would be ORed into an operator's own rule
        -- for the request role, whether that rule allows or denies.
        IF EXISTS (
            SELECT FROM pg_catalog.pg_policy AS p
            WHERE p.polrelid = target AND EXISTS (
                SELECT FROM unnest(p.polroles) AS applies(role_oid)
                WHERE CASE WHEN applies.role_oid = 0 THEN true
                           ELSE pg_catalog.pg_has_role(request_oid, applies.role_oid, 'USAGE') END
            )
        ) THEN
            RAISE EXCEPTION 'Cannot scope route reads: existing policy for the request role on %', target
                USING HINT = 'Drop the policies of this table that apply to the request role, also those for '
                    || 'PUBLIC or for a role it is a member of, or limit them to other roles '
                    || 'before upgrading; nothing was changed.';
        END IF;
        IF pg_catalog.has_any_column_privilege(request_oid, target, 'SELECT') OR EXISTS (
            SELECT FROM pg_catalog.aclexplode(baseline.relacl) AS a WHERE a.grantee = request_oid
        ) OR EXISTS (
            SELECT FROM pg_catalog.pg_attribute AS att
            CROSS JOIN LATERAL pg_catalog.aclexplode(att.attacl) AS a
            WHERE att.attrelid = target AND att.attnum > 0 AND NOT att.attisdropped AND a.grantee = request_oid
        ) THEN
            RAISE EXCEPTION 'Cannot scope route reads: existing request grant on %', target
                USING HINT = 'Revoke the grants on this table that reach the request role, also those to '
                    || 'PUBLIC or to a role it is a member of, before upgrading; nothing was changed.';
        END IF;
        -- A role that inherits the request role would have its own reads
        -- filtered by the restrictive account policy.
        IF EXISTS (
            SELECT FROM pg_catalog.pg_roles AS r
            WHERE r.oid NOT IN (request_oid, baseline.relowner) AND NOT (r.rolsuper OR r.rolbypassrls)
              AND pg_catalog.pg_has_role(r.oid, request_oid, 'USAGE')
              AND EXISTS (
                  SELECT FROM pg_catalog.pg_policy AS p
                  WHERE p.polrelid = target AND p.polpermissive AND p.polcmd IN ('r', '*')
                    AND EXISTS (
                        SELECT FROM unnest(p.polroles) AS applies(role_oid)
                        WHERE CASE WHEN applies.role_oid = 0 THEN true
                                   ELSE pg_catalog.pg_has_role(r.oid, applies.role_oid, 'USAGE') END
                    )
              )
        ) THEN
            RAISE EXCEPTION 'Cannot scope route reads: a role with a read policy on % inherits the request role', target
                USING HINT = 'Separate that role from the request role before upgrading; nothing was changed.';
        END IF;

        IF is_photos THEN
            INSERT INTO public.skadia_previous_request_rls (relation_name, was_enabled)
            VALUES (baseline.relname, false);
        END IF;
        EXECUTE pg_catalog.format(
            'CREATE POLICY request_route_account ON %s AS RESTRICTIVE FOR SELECT TO %I USING (
                 user_id = NULLIF(pg_catalog.current_setting(''app.current_user_id'', true), '''')::uuid
             )', target, request_role);
        EXECUTE pg_catalog.format(
            'CREATE POLICY request_route_read ON %s FOR SELECT TO %I USING (true)', target, request_role);
        FOREACH col IN ARRAY read_columns LOOP
            EXECUTE pg_catalog.format('GRANT SELECT (%I) ON %s TO %I', col, target, request_role);
        END LOOP;
        -- FORCE stays off: the owner keeps writing, exporting and deleting.
        EXECUTE pg_catalog.format('ALTER TABLE %s ENABLE ROW LEVEL SECURITY', target);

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
        IF pg_catalog.jsonb_array_length(owned_acl) <> pg_catalog.cardinality(read_columns) OR EXISTS (
            SELECT FROM pg_catalog.jsonb_array_elements(owned_acl) AS item
            WHERE item->>1 IS DISTINCT FROM pg_catalog.pg_get_userbyid(baseline.relowner)
               OR item->>2 IS DISTINCT FROM 'false'
        ) THEN
            RAISE EXCEPTION 'Cannot scope route reads: unexpected grant ownership on %', target
                USING HINT = 'The column grants must come from the owner of this table. Run the upgrade as '
                    || 'the owner or as a superuser; nothing was changed.';
        END IF;
        receipt := pg_catalog.jsonb_build_object(
            'version', 1, 'role', request_role, 'owner', pg_catalog.pg_get_userbyid(baseline.relowner),
            'policies', policy_shape, 'owned_acl', owned_acl, 'installed_acl', all_acl
        );
        -- Names, not catalog OIDs, keep this receipt valid after dump/restore.
        EXECUTE pg_catalog.format('COMMENT ON POLICY request_route_account ON %s IS %L',
            target, marker || receipt::text);
    END LOOP;
END
$install$;
