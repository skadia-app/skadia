-- The function checks the conditions itself again, as before; then the view
-- can go. Dropping it fails if something else was built on it. A function that
-- somebody changed is not overwritten.

DO $check$
DECLARE
    fn pg_catalog.pg_proc;
    expected_body CONSTANT text := $body$
    SELECT EXISTS (
        SELECT 1
        FROM public.skadia_view_grants g
        WHERE g.access_scope_id = p_access_scope_id
          AND g.principal_kind = 'user'
          AND g.principal_user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid
    );
$body$;
BEGIN
    SELECT p.* INTO fn FROM pg_catalog.pg_proc AS p
    WHERE p.oid = pg_catalog.to_regprocedure('public.skadia_current_user_can_view_access_scope(uuid)');
    IF NOT FOUND THEN
        RAISE EXCEPTION 'Cannot restore the share check: public.skadia_current_user_can_view_access_scope(uuid) is missing'
            USING HINT = 'Restore the function as this migration created it, then run the step again; nothing was changed.';
    END IF;
    -- Only the layout of the body may differ.
    IF NOT fn.prosecdef
       OR fn.provolatile <> 's'
       OR fn.prorettype <> 'boolean'::pg_catalog.regtype
       OR fn.prolang <> (SELECT l.oid FROM pg_catalog.pg_language AS l WHERE l.lanname = 'sql')
       OR fn.proconfig IS DISTINCT FROM ARRAY['search_path=public, pg_temp']
       OR pg_catalog.btrim(pg_catalog.regexp_replace(fn.prosrc, '\s+', ' ', 'g'))
          <> pg_catalog.btrim(pg_catalog.regexp_replace(expected_body, '\s+', ' ', 'g')) THEN
        RAISE EXCEPTION 'Cannot restore the share check: public.skadia_current_user_can_view_access_scope(uuid) was changed'
            USING HINT = 'Going back replaces the body of this function and would undo the change. Restore the function as this migration created it and carry the change over afterwards, then run the step again; nothing was changed.';
    END IF;
END
$check$;

CREATE OR REPLACE FUNCTION public.skadia_current_user_can_view_access_scope(p_access_scope_id UUID)
RETURNS BOOLEAN
LANGUAGE sql
STABLE
SECURITY DEFINER
SET search_path = public, pg_temp
AS $$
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
$$;

DROP VIEW public.skadia_view_grants;
