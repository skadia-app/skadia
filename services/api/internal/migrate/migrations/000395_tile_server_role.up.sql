-- Dedicated least-privilege database role for the tile server.
--
-- Trust boundary
-- --------------
-- The tile server has no authentication of its own. It is reachable only from
-- the API container (internal "tiles" network in docker-compose.yml), and the
-- API tile proxy (/api/v1/tiles/*) authenticates every request and replaces
-- the user_id query parameter with the caller's id before forwarding it. The
-- tile functions trust the user_id they receive; nothing below re-checks it.
--
-- This role limits what the tile server, or anyone holding its credentials,
-- can do in the database:
--   * of the application's functions, EXECUTE only on the function sources
--     listed in services/martin/config.yaml;
--   * of the application's tables, SELECT only on osm_pois, the one table
--     published as a table source;
--   * no SELECT on activities, activity_tracks, activity_geo_tags, heatmap_*
--     or any other user table, and no row-level security policy of its own.
--
-- What the role still has through PUBLIC, like every role of the cluster:
--   * CONNECT on every database of the cluster whose CONNECT privilege was not
--     revoked from PUBLIC (PostgreSQL default);
--   * TEMP, and read access to the system catalogs, to the PostGIS metadata
--     views and spatial_ref_sys, and to TimescaleDB's catalog and information
--     views. Those expose schema, extension and job metadata (table and
--     hypertable names, chunk ranges, job statistics and job error messages),
--     not rows of the application tables. The tile server needs the catalogs
--     and PostGIS views for source discovery. Revoking these grants from
--     PUBLIC would also affect every other role, so this migration leaves
--     them in place.
-- The explicit GRANT CONNECT below keeps the tile server working on clusters
-- that revoked CONNECT from PUBLIC.
--
-- Limitation: shared clusters
-- ---------------------------
-- Roles are global to a PostgreSQL cluster. When several Skadia databases
-- share one cluster, they share skadia_tiles (and skadia_readonly):
--   * each API applies its own TILES_DATABASE_URL password at startup, so
--     the installations overwrite each other's tile server password;
--   * the role can connect to every database of the cluster (see above) and
--     execute the definer functions in every database that ran this
--     migration, i.e. read the per-user tiles of every installation.
-- Run one Skadia installation per PostgreSQL cluster, or treat all
-- installations on a shared cluster as one trust domain. Per-installation
-- role names are tracked in #187.
--
-- The function sources read row-level-security-protected tables. They run as
-- SECURITY DEFINER, i.e. with the privileges of their owner (the role that
-- runs migrations and owns those tables), and keep filtering by the user_id
-- in query_params. search_path is pinned with pg_temp last, here and on the
-- skadia_* helpers they call, so temporary tables, views or types created by
-- the calling session cannot shadow the objects the functions use.
--
-- Credentials
-- -----------
-- The role is created without a password, so it cannot log in until the API
-- sets one: at startup the API applies the password from TILES_DATABASE_URL
-- as a SCRAM-SHA-256 verifier (database.EnsureTilesRolePassword). Compose
-- builds that URL from TILES_DB_PASSWORD and falls back to POSTGRES_PASSWORD
-- while an existing installation has not generated TILES_DB_PASSWORD yet; the
-- API logs a warning while both passwords are equal.
--
-- Rebuilding osm_pois (osm2pgsql in create mode, table repair) drops its
-- grants; the OSM import code and scripts/import-osm.sh grant SELECT to
-- skadia_tiles again.
--
-- A later migration that redefines one of these functions with
-- CREATE OR REPLACE resets SECURITY DEFINER and SET search_path; it must
-- repeat both, in its up and in its down file.
-- TestMigration_TileServerRole_FunctionSourcesAreDefiner checks the result of
-- the up path for every function source in the tile server config, and
-- TestMigration_TileServerRole_LaterMigrationsKeepDefiner checks the up and
-- down files of every later migration.

-- Databases of one cluster (for example parallel test databases) can run
-- this migration at the same time; the role is created only once.
DO $$
BEGIN
    IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'skadia_tiles') THEN
        CREATE ROLE skadia_tiles LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE
            NOINHERIT NOREPLICATION NOBYPASSRLS;
    END IF;
EXCEPTION WHEN duplicate_object OR unique_violation THEN
    NULL;
END
$$;

-- current_database() instead of a literal name: test databases and
-- installations with a different database name get the grant on their own
-- database.
DO $$
BEGIN
    EXECUTE format('GRANT CONNECT ON DATABASE %I TO skadia_tiles', current_database());
END
$$;
GRANT USAGE ON SCHEMA public TO skadia_tiles;

-- Table source pois_mvt.
GRANT SELECT ON TABLE public.osm_pois TO skadia_tiles;

-- A role that can create objects in public could add an overload that the
-- definer functions resolve through their search_path. PostgreSQL 15+ no
-- longer grants CREATE on public to PUBLIC; revoke it on databases that were
-- initialized earlier and still carry the old default.
DO $$
BEGIN
    IF has_schema_privilege('skadia_tiles', 'public', 'CREATE') THEN
        REVOKE CREATE ON SCHEMA public FROM PUBLIC;
    END IF;
    IF has_schema_privilege('skadia_tiles', 'public', 'CREATE') THEN
        RAISE EXCEPTION 'skadia_tiles must not have CREATE on schema public';
    END IF;
END
$$;

-- Function sources: run with the owner's privileges, pinned search_path,
-- callable only by the owner and the tile server role.
ALTER FUNCTION public.heatmap_lines_mvt(integer, integer, integer, json)
    SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp;
ALTER FUNCTION public.heatmap_points_mvt(integer, integer, integer, json)
    SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp;
ALTER FUNCTION public.summits_mvt(integer, integer, integer, json)
    SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp;
ALTER FUNCTION public.forests_mvt(integer, integer, integer, json)
    SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp;
ALTER FUNCTION public.waters_mvt(integer, integer, integer, json)
    SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp;

REVOKE EXECUTE ON FUNCTION
    public.heatmap_lines_mvt(integer, integer, integer, json),
    public.heatmap_points_mvt(integer, integer, integer, json),
    public.summits_mvt(integer, integer, integer, json),
    public.forests_mvt(integer, integer, integer, json),
    public.waters_mvt(integer, integer, integer, json)
FROM PUBLIC;

GRANT EXECUTE ON FUNCTION
    public.heatmap_lines_mvt(integer, integer, integer, json),
    public.heatmap_points_mvt(integer, integer, integer, json),
    public.summits_mvt(integer, integer, integer, json),
    public.forests_mvt(integer, integer, integer, json),
    public.waters_mvt(integer, integer, integer, json)
TO skadia_tiles;

-- Helpers called by the heatmap functions. Their own SET search_path = public
-- would put pg_temp first for relation lookups while they run with the
-- definer's privileges.
ALTER FUNCTION public.skadia_sport_tuple_filter_matches(text, text, text)
    SET search_path = pg_catalog, public, pg_temp;
ALTER FUNCTION public.skadia_heatmap_modifier_filter_matches(json, uuid)
    SET search_path = pg_catalog, public, pg_temp;
ALTER FUNCTION public.skadia_heatmap_country_filter_matches(json, uuid)
    SET search_path = pg_catalog, public, pg_temp;
