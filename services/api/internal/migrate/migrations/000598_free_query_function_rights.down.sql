SET LOCAL search_path = skadia_rules, public, pg_temp;
DO $$
DECLARE item record; r record; functions name := public.skadia_db_role('skadia_functions');
    revised text := pg_get_functiondef('skadia_rules.install_roles()'::regprocedure);
BEGIN
    FOR item IN SELECT * FROM (VALUES
        (' AND (m.roleid IS DISTINCT FROM to_regrole(quote_ident(public.skadia_db_role(''skadia_functions'')))::oid
                OR m.admin_option OR m.set_option OR NOT m.inherit_option)', ''),
        ('
    PERFORM install_function_roles();', '')
    ) AS change(old_text, new_text) LOOP
        IF strpos(revised,item.old_text)=0 THEN
            RAISE EXCEPTION 'Unexpected definition of skadia_rules.install_roles()';
        END IF;
        revised := replace(revised,item.old_text,item.new_text);
    END LOOP;
    EXECUTE revised;
    -- Restore the rights from before this migration.
    FOR r IN SELECT p.oid::regprocedure AS signature FROM pg_proc p
        WHERE EXISTS (SELECT FROM aclexplode(p.proacl) WHERE grantee=functions::regrole) LOOP
        EXECUTE format('GRANT EXECUTE ON ROUTINE %s TO PUBLIC',r.signature);
        EXECUTE format('REVOKE EXECUTE ON ROUTINE %s FROM %I',r.signature,functions);
    END LOOP;
    EXECUTE format('DROP ROLE %I',functions);
END
$$;
DROP FUNCTION install_function_roles();
DROP VIEW function_roles;
