CREATE FUNCTION public.skadia_finish_account_deletion() RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog,public,pg_temp AS $$
BEGIN
    DELETE FROM public.users WHERE id=NULLIF(current_setting('app.current_user_id',true),'')::uuid
        AND deleted_at IS NOT NULL AND purge_started_at IS NOT NULL AND NOT is_active;
    IF NOT FOUND THEN RAISE EXCEPTION 'Account deletion has not started'; END IF;
END
$$;
REVOKE ALL ON FUNCTION public.skadia_finish_account_deletion() FROM PUBLIC;
INSERT INTO skadia_rules.routine VALUES ('public.skadia_finish_account_deletion()','{account}');
