-- Both readers restrict the owner and the spatial extent at the call site.
-- Keep this an inlineable, invoker-rights function so those conditions reach
-- the indexes on heatmap_lines. Parse the filter lists once per statement.
CREATE FUNCTION public.skadia_filtered_map_lines(query_params json)
RETURNS SETOF public.heatmap_lines
LANGUAGE sql STABLE PARALLEL SAFE
AS $$
    WITH filters AS MATERIALIZED (
        SELECT NULLIF(trim(query_params->>'sport_type'), '') AS sport_filter,
               string_to_array(NULLIF(trim(query_params->>'sub_type'), ''), ',') AS sub_types,
               NULLIF(trim(query_params->>'date_from'), '')::date AS date_from,
               NULLIF(trim(query_params->>'date_to'), '')::date AS date_to,
               string_to_array(NULLIF(trim(query_params->>'include_tags'), ''), ',')::uuid[] AS include_tags_arr,
               string_to_array(NULLIF(trim(query_params->>'exclude_tags'), ''), ',')::uuid[] AS exclude_tags_arr,
               string_to_array(NULLIF(trim(query_params->>'include_gear'), ''), ',')::uuid[] AS include_gear_arr,
               string_to_array(NULLIF(trim(query_params->>'exclude_gear'), ''), ',')::uuid[] AS exclude_gear_arr
    )
    SELECT hl.*
    FROM public.heatmap_lines hl CROSS JOIN filters
    WHERE public.skadia_sport_tuple_filter_matches(sport_filter, hl.sport_type, hl.sub_type)
      AND public.skadia_heatmap_modifier_filter_matches(query_params, hl.activity_id)
      AND public.skadia_heatmap_country_filter_matches(query_params, hl.activity_id)
      AND (sub_types IS NULL OR hl.sub_type = ANY(sub_types))
      AND (date_from IS NULL OR hl.activity_date >= date_from)
      AND (date_to IS NULL OR hl.activity_date <= date_to)
      AND (include_tags_arr IS NULL OR EXISTS (
          SELECT FROM public.activity_tags at JOIN public.tags t ON t.id = at.tag_id
          WHERE at.activity_id = hl.activity_id AND t.user_id = hl.user_id AND t.id = ANY(include_tags_arr)))
      AND (exclude_tags_arr IS NULL OR NOT EXISTS (
          SELECT FROM public.activity_tags at JOIN public.tags t ON t.id = at.tag_id
          WHERE at.activity_id = hl.activity_id AND t.user_id = hl.user_id AND t.id = ANY(exclude_tags_arr)))
      AND (include_gear_arr IS NULL OR EXISTS (
          SELECT FROM public.activity_gear_assignments aga JOIN public.gear g ON g.id = aga.gear_id
          WHERE aga.activity_id = hl.activity_id AND g.user_id = hl.user_id AND aga.role_key = 'primary'
            AND aga.gear_id = ANY(include_gear_arr)))
      AND (exclude_gear_arr IS NULL OR NOT EXISTS (
          SELECT FROM public.activity_gear_assignments aga JOIN public.gear g ON g.id = aga.gear_id
          WHERE aga.activity_id = hl.activity_id AND g.user_id = hl.user_id AND aga.role_key = 'primary'
            AND aga.gear_id = ANY(exclude_gear_arr)))
$$;

CREATE FUNCTION public.skadia_map_jump_limit(query_params json)
RETURNS double precision
LANGUAGE sql IMMUTABLE PARALLEL SAFE
AS $$
    SELECT CASE WHEN threshold > '-Infinity' AND threshold < 'Infinity'
                THEN least(greatest(threshold, 100), 2000) ELSE 2000 END
    FROM (SELECT NULLIF(trim(query_params->>'teleport_threshold_m'), '')::float8 AS threshold) t
$$;

-- Keep the existing signature, owner, grants and tile geometry.
CREATE OR REPLACE FUNCTION public.heatmap_lines_mvt(z integer, x integer, y integer, query_params json DEFAULT '{}'::json)
 RETURNS bytea
 LANGUAGE plpgsql
 STABLE PARALLEL SAFE SECURITY DEFINER
 SET search_path TO 'pg_catalog', 'public', 'pg_temp'
AS $function$
DECLARE
    bounds              GEOMETRY;
    user_filter         UUID;
    mvt                 BYTEA;
    px                  FLOAT8;
    limit_m             FLOAT8;
    tolerance           FLOAT8;
    visible             GEOMETRY;
    check_area          GEOMETRY;
BEGIN
    bounds              := ST_TileEnvelope(z, x, y);  -- result is EPSG:3857
    user_filter := CASE
        WHEN TRIM(query_params->>'user_id') ~* '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
        THEN TRIM(query_params->>'user_id')::UUID
    END;
    -- Per-user source requires user_id: a missing or malformed id yields an
    -- empty tile, never the data of all users.
    IF user_filter IS NULL THEN
        RETURN ''::BYTEA;
    END IF;
    -- One screen pixel at the tile's own zoom level.
    px := (ST_XMax(bounds) - ST_XMin(bounds)) / 512;
    limit_m := public.skadia_map_jump_limit(query_params);
    tolerance := px * CASE WHEN z >= 9 THEN 0.125 ELSE 0.25 END;
    -- 32 px margin (512 of 8192 units) for the glow of lines next to the tile,
    -- plus rounding.
    visible := ST_Expand(bounds, 35 * px);
    -- Jumps are looked for in a wider area: it must reach further than limit_m
    -- beyond the drawn one, or a jump cut at its edge looks shorter than it is.
    check_area := ST_Expand(visible,
        limit_m * 1.02 * cosh(GREATEST(abs(ST_YMin(visible)), abs(ST_YMax(visible))) / 6378137.0));

    -- MATERIALIZED: the planner would otherwise compute every geometry twice.
    WITH tile_rows AS MATERIALIZED (
        SELECT
            hl.id,
            hl.activity_id::text AS activity_id,
            hl.sport_type,
            hl.sub_type,
            hl.activity_date,
            ST_AsMVTGeom(
                CASE WHEN c.may_split AND skadia_heatmap_may_jump(p.piece, limit_m)
                     THEN (SELECT ST_Collect(skadia_heatmap_simplify(l.geom, tolerance))
                           FROM skadia_heatmap_track_lines(p.piece, limit_m) AS l(geom))
                     ELSE skadia_heatmap_simplify(p.piece, tolerance) END,
                bounds, 8192, 512, true) AS geom
        FROM public.skadia_filtered_map_lines(query_params) hl
        -- Lines are split at 2000 m when they are saved. At that limit only a
        -- line across the date line can need a split, it spans half the world.
        -- Box2D reads the stored box, ST_XMax(geometry) would read every point.
        CROSS JOIN LATERAL (
            SELECT limit_m < 2000 OR ST_XMax(b) - ST_XMin(b) > 20037508 AS may_split
            FROM (SELECT Box2D(hl.geom_3857)::box3d AS b) box OFFSET 0
        ) c
        CROSS JOIN LATERAL (
            SELECT ST_ClipByBox2D(hl.geom_3857, CASE WHEN c.may_split THEN check_area ELSE visible END) AS piece OFFSET 0
        ) p
        WHERE hl.geom_3857 && visible
          AND hl.user_id = user_filter
        -- The same line lies on top in every tile.
        ORDER BY hl.id
    )
    SELECT ST_AsMVT(tile_rows.*, 'heatmap_lines', 8192, 'geom')
    INTO mvt
    FROM tile_rows
    WHERE geom IS NOT NULL;

    RETURN COALESCE(mvt, ''::BYTEA);
END;
$function$;
