-- The idempotency-key cleanup runs as an engine task from now on
-- (maintenance.idempotency_keys), on every installation alike. Remove the
-- database-side jobs where they were registered.
DO $cron_teardown$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_extension WHERE extname = 'pg_cron') THEN
        BEGIN
            IF EXISTS (SELECT 1 FROM cron.job WHERE jobname = 'gear_idemp_gc') THEN
                PERFORM cron.unschedule('gear_idemp_gc');
            END IF;
            IF EXISTS (SELECT 1 FROM cron.job WHERE jobname = 'api_idemp_gc') THEN
                PERFORM cron.unschedule('api_idemp_gc');
            END IF;
        EXCEPTION
            WHEN insufficient_privilege OR undefined_table OR invalid_schema_name THEN
                RAISE NOTICE 'pg_cron present but cron.job unavailable for current role — skipping idempotency cleanup unschedule';
        END;
    END IF;
END;
$cron_teardown$;
