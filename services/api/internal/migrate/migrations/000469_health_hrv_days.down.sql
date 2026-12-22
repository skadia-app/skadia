DROP FUNCTION health_hrv_days(uuid, date, date, text, timestamptz);

DO $$
DECLARE
    reader name := public.skadia_db_role('skadia_readonly');
    target text;
BEGIN
    FOREACH target IN ARRAY ARRAY['health_readiness_scores', 'health_hrv_night_values'] LOOP
        EXECUTE format('DROP POLICY user_isolation_direct ON %I', target);
        EXECUTE format('REVOKE SELECT ON %I FROM %I', target, reader);
        EXECUTE format('ALTER TABLE %I DISABLE ROW LEVEL SECURITY', target);
    END LOOP;
END $$;
