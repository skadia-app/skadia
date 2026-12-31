-- The guard asks the account directory whether the owner of a system tag
-- still exists. Every role that may delete a tag reads that directory. An
-- ordinary tag is deleted without that question. The installation step
-- creates the directory after the migrations. Until then no session is
-- bound to an account, and the guard asks the accounts table as before.
CREATE OR REPLACE FUNCTION public.prevent_system_tag_delete() RETURNS trigger
LANGUAGE plpgsql
SET search_path = public
AS $$
DECLARE
    owner_exists boolean;
BEGIN
    IF OLD.is_system THEN
        IF to_regclass('public.skadia_accounts') IS NULL THEN
            owner_exists := EXISTS (SELECT 1 FROM users WHERE id = OLD.user_id);
        ELSE
            owner_exists := EXISTS (SELECT 1 FROM public.skadia_accounts WHERE id = OLD.user_id);
        END IF;
        IF owner_exists THEN
            RAISE EXCEPTION 'System-Tags können nicht gelöscht werden: %', OLD.name;
        END IF;
    END IF;
    RETURN OLD;
END;
$$;
