ALTER POLICY cwt_rw ON public.chat_write_trust
    USING (user_id = current_setting('app.current_user_id', true)::uuid)
    WITH CHECK (user_id = current_setting('app.current_user_id', true)::uuid);
ALTER POLICY automation_rules_owner_all ON public.automation_rules
    USING (user_id = current_setting('app.current_user_id', true)::uuid)
    WITH CHECK (user_id = current_setting('app.current_user_id', true)::uuid);
ALTER POLICY agent_audit_purge_anonymize ON public.agent_audit_log
    USING (user_id = current_setting('app.current_user_id', true)::uuid);
ALTER POLICY agent_audit_owner_rw ON public.agent_audit_log
    USING (user_id = current_setting('app.current_user_id', true)::uuid)
    WITH CHECK (user_id = current_setting('app.current_user_id', true)::uuid);
