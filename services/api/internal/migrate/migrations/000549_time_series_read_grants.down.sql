DO $rollback$
DECLARE
    reader CONSTANT name := public.skadia_db_role('skadia_readonly');
    agent CONSTANT name := public.skadia_db_role('skadia_sql_agent');
    target regclass;
    recipient name;
    role_oid oid;
    columns text;
    remedy CONSTANT text := 'Restore the original column grants and review inherited and PUBLIC grants '
        'before rolling back; nothing was changed.';
BEGIN
    PERFORM pg_catalog.set_config('lock_timeout', '500ms', true);
    LOCK TABLE public.health_daily_summary, public.health_hrv_night_values,
        public.health_snapshots, public.segment_efforts IN ACCESS EXCLUSIVE MODE;

    FOREACH target IN ARRAY ARRAY['public.health_daily_summary'::regclass, 'public.health_hrv_night_values'::regclass,
                                  'public.health_snapshots'::regclass, 'public.segment_efforts'::regclass] LOOP
        FOREACH recipient IN ARRAY ARRAY[reader, agent] LOOP
            CONTINUE WHEN recipient = agent AND target = 'public.health_hrv_night_values'::regclass;
            SELECT oid INTO role_oid FROM pg_catalog.pg_roles WHERE rolname = recipient AND NOT (rolsuper OR rolbypassrls);

            -- The owner must still grant plain SELECT on every current column.
            -- In particular, never extend a partial grant to a later column.
            SELECT pg_catalog.string_agg(pg_catalog.quote_ident(att.attname), ', ' ORDER BY att.attnum) INTO columns
            FROM pg_catalog.pg_attribute att JOIN pg_catalog.pg_class c ON c.oid = att.attrelid
            WHERE c.oid = target AND c.relrowsecurity AND att.attnum > 0 AND NOT att.attisdropped
            HAVING pg_catalog.bool_and(EXISTS (
                SELECT FROM pg_catalog.aclexplode(att.attacl) a
                WHERE a.grantee = role_oid AND a.grantor = c.relowner AND a.privilege_type = 'SELECT' AND NOT a.is_grantable));
            IF columns IS NULL OR pg_catalog.has_table_privilege(role_oid, target, 'SELECT')
               OR EXISTS (SELECT FROM pg_catalog.pg_inherits WHERE inhparent = target
                          AND pg_catalog.has_any_column_privilege(role_oid, inhrelid, 'SELECT')) THEN
                RAISE EXCEPTION 'Cannot restore table grants for % on %', recipient, target USING HINT = remedy;
            END IF;
            EXECUTE pg_catalog.format('REVOKE SELECT (%s) ON TABLE %s FROM %I', columns, target, recipient);
            EXECUTE pg_catalog.format('GRANT SELECT ON TABLE %s TO %I', target, recipient);
            IF NOT pg_catalog.has_table_privilege(role_oid, target, 'SELECT') THEN
                RAISE EXCEPTION 'Cannot confirm table grants for % on %', recipient, target USING HINT = remedy;
            END IF;
        END LOOP;
    END LOOP;
EXCEPTION
    WHEN insufficient_privilege OR dependent_objects_still_exist THEN
        RAISE EXCEPTION 'Cannot restore time series grants as %', current_user USING HINT = 'Run as the table owner and '
            'review dependent grants, including PUBLIC, before retrying; nothing was changed.';
END
$rollback$;
