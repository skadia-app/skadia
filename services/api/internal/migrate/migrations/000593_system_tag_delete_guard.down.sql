CREATE OR REPLACE FUNCTION public.prevent_system_tag_delete() RETURNS trigger
LANGUAGE plpgsql
SET search_path = public
AS $$
BEGIN
    IF OLD.is_system = true AND EXISTS (SELECT 1 FROM users WHERE id = OLD.user_id) THEN
        RAISE EXCEPTION 'System-Tags können nicht gelöscht werden: %', OLD.name;
    END IF;
    RETURN OLD;
END;
$$;
