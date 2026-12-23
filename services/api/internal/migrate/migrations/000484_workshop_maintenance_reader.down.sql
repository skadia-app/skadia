DO $$
DECLARE
    reader name := public.skadia_db_role('skadia_readonly');
BEGIN
    EXECUTE format('REVOKE SELECT ON workshop_operations FROM %I', reader);
    EXECUTE format('REVOKE SELECT (user_id, revision, zone, taken_over_at) ON workshop_accounts FROM %I', reader);
END $$;
