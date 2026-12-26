-- Up refuses existing reader privileges, so Down removes only its own grant.
DO $$
DECLARE
    reader name := public.skadia_db_role('skadia_readonly');
BEGIN
    EXECUTE pg_catalog.format('REVOKE SELECT (user_id, id, recorded_at) ON public.workshop_requests FROM %I', reader);
END $$;
