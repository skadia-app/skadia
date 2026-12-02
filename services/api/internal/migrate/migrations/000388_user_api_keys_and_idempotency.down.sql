-- Revert scoped personal API keys and upload/ingest idempotency store.

DO $cron_teardown$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_extension WHERE extname = 'pg_cron') THEN
        BEGIN
            IF EXISTS (SELECT 1 FROM cron.job WHERE jobname = 'api_idemp_gc') THEN
                PERFORM cron.unschedule('api_idemp_gc');
            END IF;
        EXCEPTION
            WHEN insufficient_privilege OR undefined_table OR invalid_schema_name THEN
                RAISE NOTICE 'pg_cron present but cron.job unavailable for current role — skipping api_idemp_gc unschedule';
        END;
    END IF;
END;
$cron_teardown$;

DROP TABLE IF EXISTS api_idempotency_keys;
DROP TABLE IF EXISTS user_api_keys;
