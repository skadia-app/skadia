-- The restricted readers see public and shared segments of others through row
-- security. Leave out those of accounts that are marked as deleted, as the
-- application does: until the account is restored, only its imported lifts
-- stay visible, and its access scopes grant nothing.

CREATE FUNCTION public.skadia_account_active(p_user_id uuid) RETURNS boolean
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
    SELECT NOT EXISTS (SELECT FROM public.users WHERE id = p_user_id AND deleted_at IS NOT NULL);
$$;
REVOKE ALL ON FUNCTION public.skadia_account_active(uuid) FROM PUBLIC;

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

-- The accounts that are not marked as deleted and have a segment that is public
-- or shared with the current user. The policy reads them once per query; asking
-- for the account of every row is many times slower. The readers have no rights
-- on users. They see these segments, and with them their accounts, anyway. The
-- check of the SQL of the assistant does not accept a call of this function.
CREATE FUNCTION public.skadia_accounts_with_visible_segments() RETURNS SETOF uuid
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
    SELECT u.id FROM public.users u
    WHERE u.deleted_at IS NULL
      AND EXISTS (
          SELECT FROM public.segments s
          WHERE s.created_by = u.id
            AND (s.visibility = 'public'
                 OR (s.visibility = 'shared'
                     AND public.skadia_current_user_can_view_access_scope(s.access_scope_id))));
$$;
REVOKE ALL ON FUNCTION public.skadia_accounts_with_visible_segments() FROM PUBLIC;

ALTER POLICY user_isolation_segments ON segments USING (
    created_by = NULLIF(current_setting('app.current_user_id', true), '')::uuid
    OR (
        (
            visibility = 'public'
            OR (
                visibility = 'shared'
                AND access_scope_id IS NOT NULL
                AND public.skadia_current_user_can_view_access_scope(access_scope_id)
            )
        )
        AND (
            (segment_type = 'lift' AND osm_lift_id IS NOT NULL)
            OR created_by IN (SELECT public.skadia_accounts_with_visible_segments())
        )
    )
);

-- Requests of the application read the few segments of one activity. For them
-- the check per row is the fast one.
DO $$
BEGIN
    EXECUTE format('GRANT EXECUTE ON FUNCTION public.skadia_accounts_with_visible_segments() TO %I, %I',
                   public.skadia_db_role('skadia_readonly'), public.skadia_db_role('skadia_sql_agent'));
    EXECUTE format('GRANT EXECUTE ON FUNCTION public.skadia_account_active(uuid) TO %I',
                   public.skadia_db_role('skadia_request'));
    EXECUTE format($policy$
        CREATE POLICY request_segments_of_active_accounts ON segments AS RESTRICTIVE FOR SELECT TO %I USING (
            created_by = NULLIF(current_setting('app.current_user_id', true), '')::uuid
            OR (segment_type = 'lift' AND osm_lift_id IS NOT NULL)
            OR public.skadia_account_active(created_by)
        )$policy$, public.skadia_db_role('skadia_request'));
END $$;
