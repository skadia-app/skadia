-- Keep this naming rule aligned with dbrole.ForDatabase. A second underscore
-- separates the hash namespace from readable names. Never rely on identifier
-- truncation, even for long, quoted or multibyte database names.
CREATE FUNCTION public.skadia_db_role(base text, dbname text DEFAULT current_database())
RETURNS name
LANGUAGE sql IMMUTABLE STRICT PARALLEL SAFE
SET search_path = pg_catalog
AS $$
    SELECT (base || CASE WHEN dbname COLLATE "C" ~ '^[a-z0-9][a-z0-9_]{0,45}$'
            THEN '_' || dbname
            ELSE '__' || left(encode(sha256(convert_to(dbname, 'UTF8')), 'hex'), 40)
        END)::name
$$;

-- An upgrade may start with a hardened ACL. Remember exactly which direct
-- CONNECT grants rollback must restore, including the default PUBLIC grant.
CREATE TABLE public.skadia_previous_connect (
    grantee name PRIMARY KEY
);
INSERT INTO public.skadia_previous_connect
SELECT CASE WHEN a.grantee = 0 THEN 'PUBLIC' ELSE pg_get_userbyid(a.grantee) END
FROM pg_database d, aclexplode(coalesce(d.datacl, acldefault('d', d.datdba))) a
WHERE d.datname = current_database() AND a.privilege_type = 'CONNECT'
  AND (a.grantee = 0 OR pg_get_userbyid(a.grantee) IN ('skadia_tiles', 'skadia_readonly', 'skadia_sql_agent'));

-- A replay of an older provisioning step already closed public access.
-- Use its snapshot, including an explicit absence of the grant.
DO $$
BEGIN
    IF to_regclass('public.skadia_bootstrap_connect') IS NOT NULL THEN
        DELETE FROM public.skadia_previous_connect WHERE grantee = 'PUBLIC';
        INSERT INTO public.skadia_previous_connect
        SELECT 'PUBLIC' FROM public.skadia_bootstrap_connect WHERE public_connect;
        DROP TABLE public.skadia_bootstrap_connect;
    END IF;
END
$$;

-- Move the database-local grants and RLS policy targets in either direction.
-- No membership in a legacy role is needed, even during a rolling upgrade.
CREATE FUNCTION public.skadia_move_role_grants(src name, dst name)
RETURNS void
LANGUAGE plpgsql
SET search_path = pg_catalog
AS $$
DECLARE
    src_oid oid := src::regrole;
    obj record;
BEGIN
    EXECUTE format('GRANT USAGE ON SCHEMA public TO %I', dst);
    EXECUTE format('REVOKE USAGE ON SCHEMA public FROM %I', src);

    FOR obj IN
        SELECT c.oid::regclass AS relation
        FROM pg_class c, aclexplode(c.relacl) a
        WHERE c.relnamespace = 'public'::regnamespace
          AND c.relkind IN ('r', 'v', 'm', 'p', 'f')
          AND a.grantee = src_oid AND a.privilege_type = 'SELECT'
    LOOP
        EXECUTE format('GRANT SELECT ON TABLE %s TO %I', obj.relation, dst);
        EXECUTE format('REVOKE SELECT ON TABLE %s FROM %I', obj.relation, src);
    END LOOP;

    FOR obj IN
        SELECT p.oid::regprocedure AS signature
        FROM pg_proc p, aclexplode(p.proacl) a
        WHERE (p.pronamespace = 'public'::regnamespace OR
               p.oid = 'pg_catalog.set_config(text,text,boolean)'::regprocedure)
          AND a.grantee = src_oid AND a.privilege_type = 'EXECUTE'
    LOOP
        EXECUTE format('GRANT EXECUTE ON FUNCTION %s TO %I', obj.signature, dst);
        EXECUTE format('REVOKE EXECUTE ON FUNCTION %s FROM %I', obj.signature, src);
    END LOOP;

    FOR obj IN
        SELECT p.polname, p.polrelid::regclass AS relation,
               (SELECT string_agg(quote_ident(CASE WHEN r = src_oid THEN dst
                                                   ELSE pg_get_userbyid(r) END), ', ')
                  FROM unnest(p.polroles) r) AS targets
        FROM pg_policy p JOIN pg_class c ON c.oid = p.polrelid
        WHERE c.relnamespace = 'public'::regnamespace AND src_oid = ANY(p.polroles)
    LOOP
        EXECUTE format('ALTER POLICY %I ON %s TO %s', obj.polname, obj.relation, obj.targets);
    END LOOP;
END
$$;
REVOKE ALL ON FUNCTION public.skadia_move_role_grants(name, name) FROM PUBLIC;

DO $$
DECLARE
    base name;
    scoped name;
BEGIN
    -- CONNECT is additive. Removing only the legacy grants would still let
    -- every installation log in via PUBLIC. Preserve other explicit grants.
    EXECUTE format('REVOKE CONNECT ON DATABASE %I FROM PUBLIC', current_database());
    FOREACH base IN ARRAY ARRAY['skadia_readonly', 'skadia_tiles', 'skadia_sql_agent'] LOOP
        scoped := public.skadia_db_role(base);
        -- A pre-existing name could be a privileged or externally managed
        -- role. Never adopt it or reset its password.
        EXECUTE format('CREATE ROLE %I %s NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS',
                       scoped, CASE base WHEN 'skadia_tiles' THEN 'LOGIN NOINHERIT'
                                          WHEN 'skadia_readonly' THEN 'LOGIN INHERIT'
                                          ELSE 'NOLOGIN' END);
        EXECUTE format('COMMENT ON ROLE %I IS %L', scoped, 'Skadia database role for ' || current_database());
        IF base <> 'skadia_tiles' THEN
            EXECUTE format('ALTER ROLE %I SET statement_timeout = ''5000''', scoped);
        END IF;
        IF base <> 'skadia_sql_agent' THEN
            EXECUTE format('GRANT CONNECT ON DATABASE %I TO %I', current_database(), scoped);
        END IF;
        EXECUTE format('REVOKE CONNECT ON DATABASE %I FROM %I', current_database(), base);
        PERFORM public.skadia_move_role_grants(base, scoped);
    END LOOP;
    FOREACH base IN ARRAY ARRAY['skadia_readonly', 'skadia_tiles', 'skadia_sql_agent'] LOOP
        IF has_database_privilege(base, current_database(), 'CONNECT') THEN
            RAISE EXCEPTION 'Legacy role % still has CONNECT on %. Check inherited grants before upgrading.',
                base, current_database();
        END IF;
    END LOOP;
    EXECUTE format('GRANT %I TO %I', public.skadia_db_role('skadia_sql_agent'),
                   public.skadia_db_role('skadia_readonly'));
END
$$;
