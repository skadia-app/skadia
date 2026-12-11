-- Re-registers the database-side idempotency-key cleanup jobs exactly as
-- they were registered originally (gear_idemp_gc, api_idemp_gc).
DO $cron_setup$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_extension WHERE extname = 'pg_cron') THEN
        BEGIN
            PERFORM cron.schedule(
                'gear_idemp_gc',
                '0 * * * *',
                'DELETE FROM gear_idempotency_keys WHERE created_at < now() - interval ''24 hours'''
            );
            PERFORM cron.schedule(
                'api_idemp_gc',
                '0 * * * *',
                'DELETE FROM api_idempotency_keys WHERE expires_at < now()'
            );
        EXCEPTION
            WHEN insufficient_privilege OR undefined_table OR invalid_schema_name THEN
                RAISE NOTICE 'pg_cron present but cron.schedule unavailable for current role — idempotency cleanup jobs not re-registered';
        END;
    END IF;
END;
$cron_setup$;
