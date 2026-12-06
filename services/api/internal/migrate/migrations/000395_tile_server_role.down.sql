-- Restore the function sources to SECURITY INVOKER without a pinned
-- search_path, callable by PUBLIC, and the helpers to search_path = public.
ALTER FUNCTION public.heatmap_lines_mvt(integer, integer, integer, json)
    SECURITY INVOKER RESET search_path;
ALTER FUNCTION public.heatmap_points_mvt(integer, integer, integer, json)
    SECURITY INVOKER RESET search_path;
ALTER FUNCTION public.summits_mvt(integer, integer, integer, json)
    SECURITY INVOKER RESET search_path;
ALTER FUNCTION public.forests_mvt(integer, integer, integer, json)
    SECURITY INVOKER RESET search_path;
ALTER FUNCTION public.waters_mvt(integer, integer, integer, json)
    SECURITY INVOKER RESET search_path;

GRANT EXECUTE ON FUNCTION
    public.heatmap_lines_mvt(integer, integer, integer, json),
    public.heatmap_points_mvt(integer, integer, integer, json),
    public.summits_mvt(integer, integer, integer, json),
    public.forests_mvt(integer, integer, integer, json),
    public.waters_mvt(integer, integer, integer, json)
TO PUBLIC;

ALTER FUNCTION public.skadia_sport_tuple_filter_matches(text, text, text)
    SET search_path = public;
ALTER FUNCTION public.skadia_heatmap_modifier_filter_matches(json, uuid)
    SET search_path = public;
ALTER FUNCTION public.skadia_heatmap_country_filter_matches(json, uuid)
    SET search_path = public;

-- CREATE on schema public is not granted back to PUBLIC: the up migration only
-- revoked it where an old default was left over, and PostgreSQL 15+ does not
-- grant it either.

DO $$
BEGIN
    IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'skadia_tiles') THEN
        RETURN;
    END IF;

    REVOKE EXECUTE ON FUNCTION
        public.heatmap_lines_mvt(integer, integer, integer, json),
        public.heatmap_points_mvt(integer, integer, integer, json),
        public.summits_mvt(integer, integer, integer, json),
        public.forests_mvt(integer, integer, integer, json),
        public.waters_mvt(integer, integer, integer, json)
    FROM skadia_tiles;
    REVOKE SELECT ON TABLE public.osm_pois FROM skadia_tiles;
    REVOKE USAGE ON SCHEMA public FROM skadia_tiles;
    EXECUTE format('REVOKE CONNECT ON DATABASE %I FROM skadia_tiles', current_database());

    -- Roles are shared by all databases of the cluster. Keep the role when
    -- another database still grants it privileges.
    BEGIN
        DROP ROLE skadia_tiles;
    EXCEPTION WHEN dependent_objects_still_exist THEN
        RAISE NOTICE 'skadia_tiles is still referenced by another database; role kept: %', SQLERRM;
    END;
END
$$;
