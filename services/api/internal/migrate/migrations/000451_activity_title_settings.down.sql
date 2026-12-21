DO $rollback$
DECLARE
    settings CONSTANT regclass := 'public.user_enrichment_settings'::regclass;
    request_role CONSTANT name := public.skadia_db_role('skadia_request');
    request_oid CONSTANT oid := request_role::regrole::oid;
    baseline pg_catalog.pg_class%ROWTYPE;
    has_installed_policy boolean;
BEGIN
    LOCK TABLE ONLY public.user_enrichment_settings IN ACCESS EXCLUSIVE MODE;
    SELECT * INTO STRICT baseline FROM pg_catalog.pg_class WHERE oid = settings;
    -- As in the upgrade, restore the caller's search path but keep the result.
    BEGIN
        SET LOCAL search_path TO pg_catalog;
        SELECT count(*) = 1 AND COALESCE(bool_and(
            p.polname = 'request_activity_title_settings'
            AND p.polcmd = 'r' AND p.polpermissive AND p.polroles = ARRAY[request_oid]
            AND pg_catalog.obj_description(p.oid, 'pg_policy') =
                ('Skadia scoped activity title settings read: ' || pg_catalog.pg_get_expr(p.polqual, p.polrelid))
        ), false) INTO has_installed_policy
        FROM pg_catalog.pg_policy AS p WHERE p.polrelid = settings;
        RAISE SQLSTATE 'SKATS' USING MESSAGE = 'Restore the policy deparse search path';
    EXCEPTION WHEN SQLSTATE 'SKATS' THEN
        NULL;
    END;
    IF NOT baseline.relrowsecurity OR baseline.relforcerowsecurity OR NOT has_installed_policy THEN
        RAISE EXCEPTION 'Cannot roll back scoped activity title settings: row security or policy changed'
            USING ERRCODE = '0A000';
    END IF;

    -- Preserve later explicit grants and reject effective table-wide Request
    -- rights that would survive revoking the migration's narrow column grant.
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
          AND NOT (
              a.grantee = request_oid AND a.grantor = baseline.relowner AND NOT a.is_grantable
              AND a.privilege_type = 'SELECT' AND att.attname IN ('user_id', 'enable_auto_naming', 'auto_title_display_policy')
          )
    ) OR pg_catalog.has_table_privilege(request_role, settings, 'SELECT,INSERT,UPDATE,DELETE') THEN
        RAISE EXCEPTION 'Cannot roll back scoped activity title settings: non-owner row access changed'
            USING ERRCODE = '0A000';
    END IF;

    EXECUTE pg_catalog.format(
        'REVOKE SELECT (user_id, enable_auto_naming, auto_title_display_policy) ON TABLE public.user_enrichment_settings FROM %I',
        request_role);
    DROP POLICY request_activity_title_settings ON public.user_enrichment_settings;
    ALTER TABLE public.user_enrichment_settings DISABLE ROW LEVEL SECURITY;
END
$rollback$;
