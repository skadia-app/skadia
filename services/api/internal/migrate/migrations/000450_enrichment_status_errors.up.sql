DO $install$
DECLARE
    errors CONSTANT regclass := 'public.enrichment_errors'::regclass;
    request_role CONSTANT name := public.skadia_db_role('skadia_request');
    baseline pg_catalog.pg_class%ROWTYPE;
    installed_predicate text;
BEGIN
    LOCK TABLE ONLY public.enrichment_errors IN ACCESS EXCLUSIVE MODE;
    SELECT * INTO STRICT baseline FROM pg_catalog.pg_class WHERE oid = errors;

    -- Do not activate dormant policies or replace a local security configuration.
    IF baseline.relrowsecurity OR baseline.relforcerowsecurity OR EXISTS (
        SELECT FROM pg_catalog.pg_policy WHERE polrelid = errors
    ) THEN
        RAISE EXCEPTION 'Cannot scope enrichment errors: existing row security or policies'
            USING ERRCODE = '0A000',
                  HINT = 'Review the existing enrichment_errors configuration before upgrading.';
    END IF;

    IF NOT EXISTS (
        SELECT FROM pg_catalog.pg_roles
        WHERE rolname = request_role
          AND NOT (rolcanlogin OR rolsuper OR rolbypassrls)
    ) OR pg_catalog.pg_has_role(request_role, baseline.relowner, 'USAGE') OR
        pg_catalog.has_table_privilege(request_role, errors, 'TRUNCATE,TRIGGER,MAINTAIN') THEN
        RAISE EXCEPTION 'Cannot scope enrichment errors: request role has incompatible rights'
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
        WHERE att.attrelid = errors AND att.attnum > 0 AND NOT att.attisdropped
          AND a.grantee <> baseline.relowner
          AND a.privilege_type IN ('SELECT', 'INSERT', 'UPDATE')
    ) OR pg_catalog.has_table_privilege(request_role, errors, 'SELECT,INSERT,UPDATE,DELETE') THEN
        RAISE EXCEPTION 'Cannot scope enrichment errors: existing non-owner row access'
            USING ERRCODE = '0A000',
                  HINT = pg_catalog.format(
                      'Review table and column grants and whether %I inherits privileges through direct or indirect '
                      || 'membership in pg_read_all_data or pg_write_all_data. Existing grants were not changed.',
                      request_role);
    END IF;

    EXECUTE pg_catalog.format(
        'CREATE POLICY request_enrichment_errors ON public.enrichment_errors
         FOR SELECT TO %I USING (
             EXISTS (
                 SELECT FROM public.activities AS parent
                 WHERE parent.id = enrichment_errors.activity_id
                   AND parent.user_id = NULLIF(pg_catalog.current_setting(''app.current_user_id'', true), '''')::uuid
             )
         )', request_role);
    -- Canonicalize schema qualification without changing the caller's GUC.
    -- Catching this condition rolls back SET LOCAL but retains the local value.
    BEGIN
        SET LOCAL search_path TO pg_catalog;
        SELECT pg_catalog.pg_get_expr(p.polqual, p.polrelid) INTO STRICT installed_predicate
        FROM pg_catalog.pg_policy AS p WHERE p.polrelid = errors AND p.polname = 'request_enrichment_errors';
        RAISE SQLSTATE 'SK450' USING MESSAGE = 'Restore the policy deparse search path';
    EXCEPTION WHEN SQLSTATE 'SK450' THEN
        NULL;
    END;
    EXECUTE pg_catalog.format(
        'COMMENT ON POLICY request_enrichment_errors ON public.enrichment_errors IS %L',
        'Skadia scoped enrichment status read: ' || installed_predicate);
    EXECUTE pg_catalog.format(
        'GRANT SELECT (activity_id, module, error_message) ON TABLE public.enrichment_errors TO %I',
        request_role);
    ALTER TABLE public.enrichment_errors ENABLE ROW LEVEL SECURITY;
END
$install$;
