DO $$
DECLARE
    reader CONSTANT name := public.skadia_db_role('skadia_readonly');
BEGIN
    EXECUTE pg_catalog.format('REVOKE SELECT (activity_id, device_id) ON public.activity_developer_apps FROM %I', reader);
    DROP POLICY user_isolation_via_activity ON public.activity_developer_apps;
END $$;
