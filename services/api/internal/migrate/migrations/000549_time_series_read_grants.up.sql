-- Restricted roles read protected time series through column grants.
DO $apply$
DECLARE
    reader CONSTANT name := public.skadia_db_role('skadia_readonly');
    agent CONSTANT name := public.skadia_db_role('skadia_sql_agent');
    roles CONSTANT name[] := ARRAY[reader, agent, public.skadia_db_role('skadia_request'),
        public.skadia_db_role('skadia_stream'), public.skadia_db_role('skadia_tiles'), public.skadia_db_role('skadia_push')];
    target regclass;
    relation regclass;
    protected oid[];
    recipients text;
    recipient name;
    correction text;
    columns text;
    remedy CONSTANT text := 'Review direct, inherited and PUBLIC grants on the named relation. '
        'Restore the installation grants before retrying; nothing was changed.';
BEGIN
    PERFORM pg_catalog.set_config('lock_timeout', '500ms', true);
    LOCK TABLE public.health_daily_summary, public.health_hrv_night_values,
        public.health_snapshots, public.segment_efforts IN ACCESS EXCLUSIVE MODE;

    FOREACH recipient IN ARRAY roles LOOP
        IF NOT EXISTS (SELECT FROM pg_catalog.pg_roles WHERE rolname = recipient AND NOT (rolsuper OR rolbypassrls)) THEN
            RAISE EXCEPTION 'Cannot configure time series reads for %', recipient
                USING HINT = 'Restore the installation role without SUPERUSER or BYPASSRLS before retrying; nothing was changed.';
        END IF;
    END LOOP;

    FOREACH target IN ARRAY ARRAY['public.health_daily_summary'::regclass, 'public.health_hrv_night_values'::regclass,
                                  'public.health_snapshots'::regclass, 'public.segment_efforts'::regclass] LOOP
        IF NOT EXISTS (SELECT FROM pg_catalog.pg_class c JOIN timescaledb_information.hypertables h
            ON h.hypertable_schema = 'public' AND h.hypertable_name = c.relname
            WHERE c.oid = target AND c.relrowsecurity AND NOT h.compression_enabled
              AND pg_catalog.pg_has_role(c.relowner, 'USAGE')) THEN
            RAISE EXCEPTION 'Cannot configure protected time series %', target
                USING HINT = 'Run as the table owner and verify row security and uncompressed storage; nothing was changed.';
        END IF;
        SELECT pg_catalog.string_agg(pg_catalog.quote_ident(attname), ', ' ORDER BY attnum) INTO columns
        FROM pg_catalog.pg_attribute WHERE attrelid = target AND attnum > 0 AND NOT attisdropped;

        FOREACH recipient IN ARRAY ARRAY[reader, agent] LOOP
            CONTINUE WHEN recipient = agent AND target = 'public.health_hrv_night_values'::regclass;

            -- Only replace the owner's plain SELECT. A local exception needs
            -- an explicit decision before a reversible change is possible.
            IF EXISTS (
                SELECT FROM pg_catalog.pg_class c JOIN pg_catalog.pg_roles r ON r.rolname = recipient
                WHERE c.oid = target
                  AND (NOT EXISTS (SELECT FROM pg_catalog.aclexplode(c.relacl) a
                       WHERE a.grantee = r.oid AND a.grantor = c.relowner AND a.privilege_type = 'SELECT' AND NOT a.is_grantable)
                   OR EXISTS (SELECT FROM pg_catalog.pg_attribute att CROSS JOIN LATERAL pg_catalog.aclexplode(att.attacl) a
                       WHERE att.attrelid = c.oid AND a.grantee = r.oid AND a.privilege_type = 'SELECT'))
            ) THEN
                RAISE EXCEPTION 'Cannot replace the SELECT grant for % on %', recipient, target USING HINT = remedy;
            END IF;

            EXECUTE pg_catalog.format('REVOKE SELECT ON TABLE %s FROM %I', target, recipient);
            EXECUTE pg_catalog.format('GRANT SELECT (%s) ON TABLE %s TO %I', columns, target, recipient);
            IF EXISTS (SELECT FROM pg_catalog.pg_attribute WHERE attrelid = target AND attnum > 0 AND NOT attisdropped
                AND NOT pg_catalog.has_column_privilege(recipient, target, attnum, 'SELECT')) THEN
                RAISE EXCEPTION 'Cannot confirm column grants for % on %', recipient, target USING HINT = remedy;
            END IF;
        END LOOP;
    END LOOP;

    -- Apply the same partition rule to every restricted installation role.
    SELECT pg_catalog.string_agg(pg_catalog.quote_ident(r), ', ') INTO recipients FROM pg_catalog.unnest(roles) r;
    SELECT pg_catalog.array_agg(c.oid) INTO protected
    FROM timescaledb_information.hypertables h JOIN pg_catalog.pg_class c
      ON c.oid = pg_catalog.format('%I.%I', h.hypertable_schema, h.hypertable_name)::regclass
    WHERE h.hypertable_schema = 'public' AND c.relrowsecurity;
    FOR relation IN
        SELECT inhrelid::regclass FROM pg_catalog.pg_inherits WHERE inhparent = ANY(protected) ORDER BY inhrelid
    LOOP
        EXECUTE pg_catalog.format('REVOKE ALL PRIVILEGES ON TABLE %s FROM %s', relation, recipients);
    END LOOP;

    -- Verify effective rights, including PUBLIC and inherited grants.
    WITH relations AS (
        SELECT pg_catalog.unnest(protected) AS oid, false AS child
        UNION ALL SELECT inhrelid, true FROM pg_catalog.pg_inherits WHERE inhparent = ANY(protected)
    )
    SELECT oid::regclass, r INTO relation, recipient FROM relations CROSS JOIN pg_catalog.unnest(roles) r
    WHERE pg_catalog.has_table_privilege(r, oid, 'SELECT,INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER,MAINTAIN')
       OR (child AND pg_catalog.has_any_column_privilege(r, oid, 'SELECT,INSERT,UPDATE,REFERENCES'))
    LIMIT 1;
    IF relation IS NOT NULL THEN
        -- Identify the grantee only on refusal. Column grants are valid on protected time series.
        WITH grants AS (
            SELECT a.grantee, a.privilege_type
            FROM pg_catalog.pg_class c CROSS JOIN LATERAL pg_catalog.aclexplode(c.relacl) a
            WHERE c.oid = relation
            UNION ALL
            SELECT a.grantee, a.privilege_type
            FROM pg_catalog.pg_attribute att CROSS JOIN LATERAL pg_catalog.aclexplode(att.attacl) a
            WHERE att.attrelid = relation AND att.attnum > 0 AND NOT att.attisdropped
              AND NOT (relation = ANY(protected))
        )
        SELECT CASE
            WHEN g.grantee = 0 THEN pg_catalog.format('Revoke the %s grant from PUBLIC on %s.', g.privilege_type, relation)
            WHEN r.rolname = recipient THEN pg_catalog.format('Revoke the direct %s grant from %I on %s.',
                                                             g.privilege_type, recipient, relation)
            ELSE pg_catalog.format('End membership in %I for %I or revoke the %s grant from %I on %s.',
                                   r.rolname, recipient, g.privilege_type, r.rolname, relation)
        END INTO correction
        FROM grants g LEFT JOIN pg_catalog.pg_roles r ON r.oid = g.grantee
        WHERE CASE WHEN g.grantee = 0 THEN true ELSE pg_catalog.pg_has_role(recipient, g.grantee, 'USAGE') END
        LIMIT 1;

        IF correction IS NULL THEN
            -- Predefined roles grant privileges independently of relation ACLs.
            SELECT pg_catalog.format('End membership in %I for %I, including through other roles.', rolname, recipient)
            INTO correction FROM pg_catalog.pg_roles
            WHERE rolname IN ('pg_read_all_data', 'pg_write_all_data', 'pg_maintain')
              AND pg_catalog.pg_has_role(recipient, oid, 'USAGE')
            LIMIT 1;
        END IF;
        RAISE EXCEPTION 'Cannot confirm time series grants for % on %', recipient, relation
            USING HINT = COALESCE(correction, 'Review effective grants and role memberships on the named relation.')
                         || ' Retry after correcting the grants; nothing was changed.';
    END IF;
EXCEPTION
    WHEN insufficient_privilege OR dependent_objects_still_exist THEN
        RAISE EXCEPTION 'Cannot set time series grants as %', current_user USING HINT = 'Run as the table owner and '
            'review dependent grants, including PUBLIC, before retrying; nothing was changed.';
END
$apply$;
