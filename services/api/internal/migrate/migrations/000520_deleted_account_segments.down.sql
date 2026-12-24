DROP POLICY request_segments_of_active_accounts ON segments;

ALTER POLICY user_isolation_segments ON segments USING (
    visibility = 'public'
    OR created_by = NULLIF(current_setting('app.current_user_id', true), '')::uuid
    OR (
        visibility = 'shared'
        AND access_scope_id IS NOT NULL
        AND public.skadia_current_user_can_view_access_scope(access_scope_id)
    )
);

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
          AND g.revoked_at IS NULL
          AND g.principal_kind = 'user'
          AND g.principal_user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid
          AND g.permission = 'view'
    );
$$;

DROP FUNCTION public.skadia_accounts_with_visible_segments();
DROP FUNCTION public.skadia_account_active(uuid);
