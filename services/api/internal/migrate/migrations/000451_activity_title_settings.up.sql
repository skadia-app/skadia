DO $install$
DECLARE
    settings CONSTANT regclass := 'public.user_enrichment_settings'::regclass;
    request_role CONSTANT name := public.skadia_db_role('skadia_request');
    baseline pg_catalog.pg_class%ROWTYPE;
    installed_predicate text;
BEGIN
    LOCK TABLE ONLY public.user_enrichment_settings IN ACCESS EXCLUSIVE MODE;
    SELECT * INTO STRICT baseline FROM pg_catalog.pg_class WHERE oid = settings;

    -- Do not activate dormant policies or replace a local security configuration.
    IF baseline.relrowsecurity OR baseline.relforcerowsecurity OR EXISTS (
        SELECT FROM pg_catalog.pg_policy WHERE polrelid = settings
    ) THEN
        RAISE EXCEPTION 'Cannot scope activity title settings: existing row security or policies'
            USING ERRCODE = '0A000',
                  HINT = 'Review the existing user_enrichment_settings configuration before upgrading.';
    END IF;

    IF NOT EXISTS (
        SELECT FROM pg_catalog.pg_roles
        WHERE rolname = request_role
          AND NOT (rolcanlogin OR rolsuper OR rolbypassrls)
    ) OR pg_catalog.pg_has_role(request_role, baseline.relowner, 'MEMBER') OR
        pg_catalog.has_table_privilege(request_role, settings, 'TRUNCATE,TRIGGER,MAINTAIN') THEN
        RAISE EXCEPTION 'Cannot scope activity title settings: request role has incompatible rights'
            USING ERRCODE = '0A000';
    END IF;

    -- Keep explicit table/column grants and the owner path unchanged. Unrelated
    -- cluster roles follow normal RLS; Request must not inherit table-wide rights.
    IF EXISTS (
        SELECT FROM pg_catalog.aclexplode(baseline.relacl) AS a
        WHERE a.grantee <> baseline.relowner
          AND a.privilege_type IN ('SELECT', 'INSERT', 'UPDATE', 'DELETE')
    ) OR EXISTS (
        SELECT FROM pg_catalog.pg_attribute AS att
        CROSS JOIN LATERAL pg_catalog.aclexplode(att.attacl) AS a
        WHERE att.attrelid = settings AND att.attnum > 0 AND NOT att.attisdropped
          AND a.grantee <> baseline.relowner
          AND a.privilege_type IN ('SELECT', 'INSERT', 'UPDATE')
    ) OR pg_catalog.has_table_privilege(request_role, settings, 'SELECT,INSERT,UPDATE,DELETE') THEN
        RAISE EXCEPTION 'Cannot scope activity title settings: existing non-owner row access'
            USING ERRCODE = '0A000',
                  HINT = pg_catalog.format(
                      'Review table and column grants and whether %I inherits privileges through direct or indirect '
                      || 'membership in pg_read_all_data or pg_write_all_data. Existing grants were not changed.',
                      request_role);
    END IF;

    EXECUTE pg_catalog.format(
        'CREATE POLICY request_activity_title_settings ON public.user_enrichment_settings
         FOR SELECT TO %I USING (
             user_id = NULLIF(pg_catalog.current_setting(''app.current_user_id'', true), '''')::uuid
         )', request_role);
    -- Canonicalize schema qualification without changing the caller's GUC.
    -- Catching this condition rolls back SET LOCAL but retains the local value.
    BEGIN
        SET LOCAL search_path TO pg_catalog;
        SELECT pg_catalog.pg_get_expr(p.polqual, p.polrelid) INTO STRICT installed_predicate
        FROM pg_catalog.pg_policy AS p WHERE p.polrelid = settings AND p.polname = 'request_activity_title_settings';
        RAISE SQLSTATE 'SKATS' USING MESSAGE = 'Restore the policy deparse search path';
    EXCEPTION WHEN SQLSTATE 'SKATS' THEN
        NULL;
    END;
    EXECUTE pg_catalog.format(
        'COMMENT ON POLICY request_activity_title_settings ON public.user_enrichment_settings IS %L',
        'Skadia scoped activity title settings read: ' || installed_predicate);
    EXECUTE pg_catalog.format(
        'GRANT SELECT (user_id, enable_auto_naming, auto_title_display_policy) ON TABLE public.user_enrichment_settings TO %I',
        request_role);
    ALTER TABLE public.user_enrichment_settings ENABLE ROW LEVEL SECURITY;
END
$install$;
