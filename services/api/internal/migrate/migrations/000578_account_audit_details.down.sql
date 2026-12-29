-- Remove the write rule. Discarded details cannot be reconstructed.
DROP TRIGGER minimize_account_audit_details ON public.auth_audit_log;
DROP FUNCTION public.minimize_account_audit_details();
DROP FUNCTION public.is_account_audit_event(text);
