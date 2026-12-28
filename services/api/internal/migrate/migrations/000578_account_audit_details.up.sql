CREATE FUNCTION public.is_account_audit_event(kind text) RETURNS boolean
LANGUAGE sql IMMUTABLE STRICT PARALLEL SAFE AS $$
    SELECT kind IN ('bootstrap_admin_created', 'admin_create_user', 'admin_delete_user', 'email_changed');
$$;

-- Older API processes can keep writing during a rolling upgrade. Apply the
-- same rule to their events and to history, including rows with no actor.
CREATE FUNCTION public.minimize_account_audit_details() RETURNS trigger
LANGUAGE plpgsql SET search_path = pg_catalog AS $$
BEGIN
    NEW.details := NULLIF(NEW.details - ARRAY[
        'username', 'target_username', 'target_email', 'old_email', 'new_email'
    ], '{}'::jsonb);
    RETURN NEW;
END;
$$;

CREATE TRIGGER minimize_account_audit_details
BEFORE INSERT OR UPDATE OF details ON public.auth_audit_log
FOR EACH ROW WHEN (
    public.is_account_audit_event(NEW.event_type)
    AND jsonb_typeof(NEW.details) = 'object'
) EXECUTE FUNCTION public.minimize_account_audit_details();

-- Do not infer missing target IDs from addresses that may have changed owners.
UPDATE public.auth_audit_log SET details = details
WHERE public.is_account_audit_event(event_type)
  AND details IS NOT NULL;
