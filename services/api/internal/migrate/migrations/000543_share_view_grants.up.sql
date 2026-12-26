-- One definition of the shares that are in force, for the readers that go
-- through row security. skadia_view_grants has one row per view grant that is
-- not revoked, in an access scope that is not revoked and whose owner is not
-- marked as deleted. skadia_current_user_can_view_access_scope reads it instead
-- of repeating these conditions; what it returns does not change, and it keeps
-- its owner, attributes and grants.
--
-- The view belongs to the owner of the function, which reads it with the rights
-- of that role. Nobody else may read it: it is no way to list grants.
--
-- The application writes the same conditions into its own queries, in
-- openAccessScopeSQL (internal/database/object_access.go). A change of the
-- rule belongs in both.

-- The function gets a new body. One that somebody changed is not overwritten.
DO $check$
DECLARE
    fn pg_catalog.pg_proc;
    expected_body CONSTANT text := $body$
    SELECT EXISTS (
        SELECT 1
        FROM public.object_access_scopes s
        JOIN public.object_access_grants g ON g.access_scope_id = s.id
        WHERE s.id = p_access_scope_id
          AND s.revoked_at IS NULL
          AND (s.owner_user_id IS NULL OR public.skadia_account_active(s.owner_user_id))
          AND g.revoked_at IS NULL
          AND g.principal_kind = 'user'
          AND g.principal_user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid
          AND g.permission = 'view'
    );
$body$;
    fn_owner pg_catalog.pg_roles;
    runner pg_catalog.pg_roles;
BEGIN
    SELECT p.* INTO fn FROM pg_catalog.pg_proc AS p
    WHERE p.oid = pg_catalog.to_regprocedure('public.skadia_current_user_can_view_access_scope(uuid)');
    IF NOT FOUND THEN
        RAISE EXCEPTION 'Cannot move the share check: public.skadia_current_user_can_view_access_scope(uuid) is missing'
            USING HINT = 'Restore the function as the earlier migrations created it, then start the migration again; nothing was changed.';
    END IF;
    -- Only the layout of the body may differ.
    IF NOT fn.prosecdef
       OR fn.provolatile <> 's'
       OR fn.prorettype <> 'boolean'::pg_catalog.regtype
       OR fn.prolang <> (SELECT l.oid FROM pg_catalog.pg_language AS l WHERE l.lanname = 'sql')
       OR fn.proconfig IS DISTINCT FROM ARRAY['search_path=public, pg_temp']
       OR pg_catalog.btrim(pg_catalog.regexp_replace(fn.prosrc, '\s+', ' ', 'g'))
          <> pg_catalog.btrim(pg_catalog.regexp_replace(expected_body, '\s+', ' ', 'g')) THEN
        RAISE EXCEPTION 'Cannot move the share check: public.skadia_current_user_can_view_access_scope(uuid) was changed'
            USING HINT = 'The migration replaces the body of this function and would undo the change. Restore the function as the earlier migrations created it and carry the change over afterwards, then start the migration again; nothing was changed.';
    END IF;

    IF pg_catalog.to_regclass('public.skadia_view_grants') IS NOT NULL
       OR pg_catalog.to_regtype('public.skadia_view_grants') IS NOT NULL THEN
        RAISE EXCEPTION 'Cannot move the share check: the name public.skadia_view_grants is in use'
            USING HINT = 'Rename or remove the object of that name, then start the migration again; nothing was changed.';
    END IF;

    -- The view goes to the owner of the function, and the function gets a new
    -- body. Both need a role that can act for that owner.
    SELECT r.* INTO STRICT fn_owner FROM pg_catalog.pg_roles AS r WHERE r.oid = fn.proowner;
    SELECT r.* INTO STRICT runner FROM pg_catalog.pg_roles AS r WHERE r.rolname = current_user;
    IF NOT runner.rolsuper AND runner.oid <> fn_owner.oid AND NOT (
           pg_catalog.pg_has_role(runner.oid, fn_owner.oid, 'USAGE')
           AND pg_catalog.pg_has_role(runner.oid, fn_owner.oid, 'SET')
           AND pg_catalog.has_schema_privilege(fn_owner.oid, 'public', 'CREATE')) THEN
        RAISE EXCEPTION 'Cannot move the share check: role % cannot act for role %, the owner of public.skadia_current_user_can_view_access_scope(uuid)',
                pg_catalog.quote_ident(runner.rolname), pg_catalog.quote_ident(fn_owner.rolname)
            USING HINT = 'Run the migration as that owner or as a superuser, or give the function to the role that runs migrations, then start the migration again; nothing was changed.';
    END IF;
END
$check$;

CREATE VIEW public.skadia_view_grants
WITH (security_invoker = false) AS
SELECT g.access_scope_id,
       g.principal_kind,
       g.principal_user_id,
       g.link_token_hash
FROM public.object_access_grants AS g
JOIN public.object_access_scopes AS s ON s.id = g.access_scope_id
WHERE g.permission = 'view'
  AND g.revoked_at IS NULL
  AND s.revoked_at IS NULL
  AND (s.owner_user_id IS NULL OR public.skadia_account_active(s.owner_user_id));

COMMENT ON VIEW public.skadia_view_grants IS
    'View grants in force: not revoked, in a scope that is not revoked and whose owner is not marked as deleted. Read only by skadia_current_user_can_view_access_scope, with the rights of its owner: give the view and the function to a new owner together.';

DO $owner$
DECLARE
    fn_owner pg_catalog.pg_roles;
    source record;
    grantee record;
BEGIN
    SELECT r.* INTO STRICT fn_owner
    FROM pg_catalog.pg_proc AS p
    JOIN pg_catalog.pg_roles AS r ON r.oid = p.proowner
    WHERE p.oid = 'public.skadia_current_user_can_view_access_scope(uuid)'::pg_catalog.regprocedure;

    -- Keep the installation compatibility checks. The account-status helper
    -- is the same existing dependency as before.
    IF NOT pg_catalog.has_function_privilege(fn_owner.oid, 'public.skadia_account_active(uuid)'::pg_catalog.regprocedure, 'EXECUTE') THEN
        RAISE EXCEPTION 'Cannot move the share check: role % cannot execute public.skadia_account_active(uuid)',
                pg_catalog.quote_ident(fn_owner.rolname)
            USING HINT = 'Use a supported migration plan for this customized installation; nothing was changed.';
    END IF;
    FOR source IN
        SELECT c.oid, c.relname,
               pg_catalog.has_table_privilege(fn_owner.oid, c.oid, 'SELECT') AS readable,
               c.relrowsecurity AND NOT (fn_owner.rolsuper OR fn_owner.rolbypassrls
                   OR (c.relowner = fn_owner.oid AND NOT c.relforcerowsecurity)) AS filtered
        FROM pg_catalog.pg_class AS c
        WHERE c.oid IN ('public.object_access_grants'::pg_catalog.regclass,
                        'public.object_access_scopes'::pg_catalog.regclass,
                        'public.users'::pg_catalog.regclass)
        ORDER BY c.relname
    LOOP
        IF NOT source.readable OR source.filtered THEN
            RAISE EXCEPTION 'Cannot move the share check: role % cannot read all rows of public.%',
                    pg_catalog.quote_ident(fn_owner.rolname), pg_catalog.quote_ident(source.relname)
                USING HINT = 'This role owns public.skadia_current_user_can_view_access_scope(uuid). Give the function to the owner of the tables, or grant the role SELECT on the table and exempt it from row security there, then start the migration again; nothing was changed.';
        END IF;
    END LOOP;

    EXECUTE pg_catalog.format('ALTER VIEW public.skadia_view_grants OWNER TO %I', fn_owner.rolname);

    -- Remove grants copied from the defaults of an installation.
    REVOKE ALL ON TABLE public.skadia_view_grants FROM PUBLIC;
    FOR grantee IN
        SELECT DISTINCT r.rolname
        FROM pg_catalog.pg_class AS c
        CROSS JOIN LATERAL pg_catalog.aclexplode(c.relacl) AS acl
        JOIN pg_catalog.pg_roles AS r ON r.oid = acl.grantee
        WHERE c.oid = 'public.skadia_view_grants'::pg_catalog.regclass AND acl.grantee <> c.relowner
    LOOP
        EXECUTE pg_catalog.format('REVOKE ALL ON TABLE public.skadia_view_grants FROM %I CASCADE', grantee.rolname);
    END LOOP;
END
$owner$;

CREATE OR REPLACE FUNCTION public.skadia_current_user_can_view_access_scope(p_access_scope_id UUID)
RETURNS BOOLEAN
LANGUAGE sql
STABLE
SECURITY DEFINER
SET search_path = public, pg_temp
AS $$
    SELECT EXISTS (
        SELECT 1
        FROM public.skadia_view_grants g
        WHERE g.access_scope_id = p_access_scope_id
          AND g.principal_kind = 'user'
          AND g.principal_user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid
    );
$$;
