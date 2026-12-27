-- Display titles depend only on these two account preferences. The free
-- query role must not acquire access, even through role membership.
DO $$
DECLARE
    settings CONSTANT regclass := 'public.user_enrichment_settings';
    reader CONSTANT name := public.skadia_db_role('skadia_readonly');
    free_query CONSTANT name := public.skadia_db_role('skadia_sql_agent');
    reader_oid oid;
    problem text;
BEGIN
    LOCK TABLE ONLY public.user_enrichment_settings IN ACCESS EXCLUSIVE MODE;
    SELECT oid INTO STRICT reader_oid FROM pg_catalog.pg_roles WHERE rolname = reader;
    IF NOT (SELECT relrowsecurity FROM pg_catalog.pg_class WHERE oid = settings) THEN
        problem := 'row security is disabled';
    ELSIF EXISTS (SELECT FROM pg_catalog.pg_roles r
                  WHERE pg_catalog.pg_has_role(reader_oid, r.oid, 'MEMBER')
                    AND (r.rolsuper OR r.rolbypassrls OR r.rolcreaterole)) THEN
        problem := 'reader has incompatible role attributes';
    ELSIF pg_catalog.pg_has_role(reader_oid, (SELECT relowner FROM pg_catalog.pg_class WHERE oid = settings), 'MEMBER') THEN
        problem := 'reader belongs to the table owner role';
    ELSIF pg_catalog.has_any_column_privilege(reader_oid, settings, 'SELECT') THEN
        problem := 'reader has existing column access';
    ELSIF EXISTS (SELECT FROM pg_catalog.pg_policy p, unnest(p.polroles) role_id
                  WHERE p.polrelid = settings AND p.polcmd IN ('*', 'r') AND p.polpermissive
                    AND (role_id = 0 OR pg_catalog.pg_has_role(reader_oid, role_id, 'USAGE'))) THEN
        problem := 'an existing permissive read policy applies to the reader';
    END IF;
    IF problem IS NOT NULL THEN
        RAISE EXCEPTION 'Cannot scope activity title preferences: %', problem
            USING ERRCODE = '0A000',
                  HINT = 'Review row security, policies and reader privileges on public.user_enrichment_settings before upgrading.';
    END IF;
    EXECUTE pg_catalog.format(
        'CREATE POLICY reader_activity_title_settings ON public.user_enrichment_settings
         FOR SELECT TO %I USING (user_id = NULLIF(pg_catalog.current_setting(''app.current_user_id'', true), '''')::uuid)', reader);
    EXECUTE pg_catalog.format(
        'GRANT SELECT (user_id, enable_auto_naming, auto_title_display_policy) ON public.user_enrichment_settings TO %I', reader);
    IF pg_catalog.has_any_column_privilege(free_query, settings, 'SELECT')
       OR pg_catalog.pg_has_role(free_query, reader, 'MEMBER') THEN
        RAISE EXCEPTION 'The free query role must not have access to activity title preferences'
            USING ERRCODE = '0A000',
                  HINT = 'Review free query role memberships and grants on public.user_enrichment_settings before upgrading.';
    END IF;
END $$;
