-- Replay the account's history under the existing owner policies. The
-- request receipts, review queues and number allocator remain private.
DO $$
DECLARE
    reader name := public.skadia_db_role('skadia_readonly');
BEGIN
    EXECUTE format('GRANT SELECT (user_id, revision, zone, taken_over_at) ON workshop_accounts TO %I', reader);
    EXECUTE format('GRANT SELECT ON workshop_operations TO %I', reader);
END $$;
