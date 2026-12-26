-- The service history names when each entry was recorded. That time is kept
-- on the request receipt. The read-only role may read it together with the
-- key of the receipt; hashes, stored results and counts remain private.
--
-- The grant relies on the account rule of the table to select the rows. It
-- is given only when row-level security is on, the rule workshop_owner
-- applies to all roles and all commands with the reading condition this
-- schema created it with, and no other permissive rule lets the read-only
-- role read rows. The role and starting grants must also match the supported
-- read-only configuration. An unsupported starting state is left unchanged.
DO $$
DECLARE
    target CONSTANT regclass := 'public.workshop_requests';
    reader CONSTANT name := public.skadia_db_role('skadia_readonly');
    reader_oid oid;
    other_rule name;
    other_rule_is_public boolean;
BEGIN
    LOCK TABLE ONLY public.workshop_requests IN ACCESS EXCLUSIVE MODE;
    SELECT oid INTO reader_oid FROM pg_catalog.pg_roles WHERE rolname = reader;
    IF reader_oid IS NULL THEN
        RAISE EXCEPTION 'the read-only role % does not exist', reader
            USING HINT = 'Run the earlier migrations, which create the role, then run this migration again; nothing was changed.';
    END IF;

    IF NOT EXISTS (SELECT FROM pg_catalog.pg_roles WHERE oid = reader_oid AND rolcanlogin AND rolinherit)
       OR EXISTS (SELECT FROM pg_catalog.pg_roles AS r
                  WHERE pg_catalog.pg_has_role(reader_oid, r.oid, 'MEMBER')
                    AND (r.rolsuper OR r.rolbypassrls OR r.rolcreatedb OR r.rolcreaterole OR r.rolreplication))
       OR pg_catalog.pg_has_role(reader_oid, (SELECT relowner FROM pg_catalog.pg_class WHERE oid = target), 'MEMBER') THEN
        RAISE EXCEPTION 'workshop_requests has an unsupported read-only role configuration'
            USING HINT = 'Review the read-only role configuration before upgrading; nothing was changed.';
    END IF;

    -- Refuse existing reader privileges rather than risk removing them in Down.
    IF pg_catalog.has_any_column_privilege(reader_oid, target, 'SELECT') THEN
        RAISE EXCEPTION 'workshop_requests has existing read-only role privileges'
            USING HINT = 'Review the existing grants before upgrading; nothing was changed.';
    END IF;

    IF NOT (SELECT relrowsecurity FROM pg_catalog.pg_class WHERE oid = target)
       OR NOT EXISTS (SELECT FROM pg_catalog.pg_policy WHERE polrelid = target AND polname = 'workshop_owner'
                      AND polpermissive AND polcmd = '*' AND polroles = ARRAY[0::oid]) THEN
        RAISE EXCEPTION 'workshop_requests has no row-level security with the account rule workshop_owner'
            USING HINT = 'Enable row-level security on workshop_requests and restore the policy workshop_owner for all roles and all commands, then run the migration again; nothing was changed.';
    END IF;

    -- workshop_owner is the only permissive rule this schema has on the
    -- table. Another one for the read-only role, a role it belongs to, or
    -- PUBLIC would add its rows to what the role reads.
    SELECT p.polname, 0 = ANY (p.polroles) INTO other_rule, other_rule_is_public
    FROM pg_catalog.pg_policy AS p
    WHERE p.polrelid = target AND p.polpermissive AND p.polcmd IN ('*', 'r') AND p.polname <> 'workshop_owner'
      AND EXISTS (SELECT FROM unnest(p.polroles) AS applies(role_oid)
                  WHERE applies.role_oid = 0 OR pg_catalog.pg_has_role(reader_oid, applies.role_oid, 'USAGE'))
    ORDER BY p.polname
    LIMIT 1;
    IF other_rule IS NOT NULL THEN
        RAISE EXCEPTION 'workshop_requests has the further permissive policy %, which applies to %', other_rule,
                CASE WHEN other_rule_is_public THEN 'PUBLIC' ELSE 'the read-only role' END
            USING HINT = CASE WHEN other_rule_is_public
                THEN 'Remove that policy or limit it to roles other than PUBLIC and the read-only role'
                ELSE 'Remove that policy or limit it to other roles' END
                || ', then run the migration again; nothing was changed.';
    END IF;

    -- The condition is compared with that of a rule created here from the
    -- text of the schema, so both are read back the same way.
    CREATE POLICY skadia_expected_workshop_owner ON public.workshop_requests
        USING (user_id = nullif(current_setting('app.current_user_id', true), '')::uuid);
    IF (SELECT pg_catalog.pg_get_expr(polqual, polrelid) FROM pg_catalog.pg_policy
        WHERE polrelid = target AND polname = 'workshop_owner')
       IS DISTINCT FROM
       (SELECT pg_catalog.pg_get_expr(polqual, polrelid) FROM pg_catalog.pg_policy
        WHERE polrelid = target AND polname = 'skadia_expected_workshop_owner') THEN
        RAISE EXCEPTION 'the account rule workshop_owner of workshop_requests has another condition than this schema gave it'
            USING HINT = 'Restore the policy workshop_owner as the schema defines it, then run the migration again; nothing was changed.';
    END IF;
    DROP POLICY skadia_expected_workshop_owner ON public.workshop_requests;

    EXECUTE pg_catalog.format('GRANT SELECT (user_id, id, recorded_at) ON public.workshop_requests TO %I', reader);
END $$;
