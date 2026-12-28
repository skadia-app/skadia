DO $$
DECLARE item record; original text; revised text;
BEGIN
    SELECT rights INTO STRICT original FROM skadia_rules.purpose WHERE task='admin' AND rel='users';
    FOR item IN SELECT * FROM (VALUES
        ('must_change_password,purge_started_at)', 'must_change_password,purge_started_at,hotfolder_enabled,locale,library_dir_name)'),
        ('password_hash,password_changed_at)', 'password_hash,password_changed_at,pending_email,hotfolder_enabled,library_dir_name)')
    ) AS columns(old_list, new_list) LOOP
        revised := replace(original,item.old_list,item.new_list);
        IF revised IS NOT DISTINCT FROM original THEN
            RAISE EXCEPTION 'Unexpected account management rights for %',item.old_list;
        END IF;
        original := revised;
    END LOOP;
    UPDATE skadia_rules.purpose SET rights=original WHERE task='admin' AND rel='users';
END
$$;
