-- A session without an account has an empty account setting. These rules
-- then match no row, on the side that reads and on the side that writes,
-- instead of failing on the conversion. The purge rule keeps its own check.
ALTER POLICY agent_audit_owner_rw ON public.agent_audit_log
    USING (user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid)
    WITH CHECK (user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid);
ALTER POLICY agent_audit_purge_anonymize ON public.agent_audit_log
    USING (user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid);
ALTER POLICY automation_rules_owner_all ON public.automation_rules
    USING (user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid)
    WITH CHECK (user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid);
ALTER POLICY cwt_rw ON public.chat_write_trust
    USING (user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid)
    WITH CHECK (user_id = NULLIF(current_setting('app.current_user_id', true), '')::uuid);
