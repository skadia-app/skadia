-- The rule preview reads through the read-only role. A condition on a device
-- also asks for the apps of an activity, so that role may read which activity
-- used which device. The application IDs and names remain private.
DO $$
DECLARE
    reader CONSTANT name := public.skadia_db_role('skadia_readonly');
BEGIN
    EXECUTE pg_catalog.format('CREATE POLICY user_isolation_via_activity ON public.activity_developer_apps FOR SELECT TO %I
        USING (activity_id IN (SELECT id FROM public.activities
                               WHERE user_id = NULLIF(current_setting(''app.current_user_id'', true), '''')::uuid))', reader);
    EXECUTE pg_catalog.format('GRANT SELECT (activity_id, device_id) ON public.activity_developer_apps TO %I', reader);
END $$;
