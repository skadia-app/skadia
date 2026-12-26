-- Restores the previous tile function and split rule. Stored lines stay valid.
CREATE OR REPLACE FUNCTION public.heatmap_lines_mvt(z integer, x integer, y integer, query_params json DEFAULT '{}'::json)
 RETURNS bytea
 LANGUAGE plpgsql
 STABLE PARALLEL SAFE SECURITY DEFINER
 SET search_path TO 'pg_catalog', 'public', 'pg_temp'
AS $function$
DECLARE
    bounds              GEOMETRY;
    user_filter         UUID;
    sport_filter        TEXT;
    sub_type_filter     TEXT;
    date_from           DATE;
    date_to             DATE;
    teleport_threshold  FLOAT8;
    sample_interval     FLOAT8;
    include_tags_arr    UUID[];
    exclude_tags_arr    UUID[];
    include_gear_arr    UUID[];
    exclude_gear_arr    UUID[];
    mvt                 BYTEA;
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
    sport_filter        := NULLIF(TRIM(query_params->>'sport_type'), '');
    sub_type_filter     := NULLIF(TRIM(query_params->>'sub_type'), '');
    date_from           := NULLIF(TRIM(query_params->>'date_from'), '')::DATE;
    date_to             := NULLIF(TRIM(query_params->>'date_to'), '')::DATE;
    teleport_threshold  := NULLIF(TRIM(query_params->>'teleport_threshold_m'), '')::FLOAT8;
    sample_interval     := NULLIF(TRIM(query_params->>'sample_interval_m'), '')::FLOAT8;

    -- Tag/Gear filter arrays (comma-separated UUIDs)
    SELECT array_agg(v::UUID) INTO include_tags_arr
      FROM unnest(string_to_array(NULLIF(TRIM(query_params->>'include_tags'), ''), ',')) v;
    SELECT array_agg(v::UUID) INTO exclude_tags_arr
      FROM unnest(string_to_array(NULLIF(TRIM(query_params->>'exclude_tags'), ''), ',')) v;
    SELECT array_agg(v::UUID) INTO include_gear_arr
      FROM unnest(string_to_array(NULLIF(TRIM(query_params->>'include_gear'), ''), ',')) v;
    SELECT array_agg(v::UUID) INTO exclude_gear_arr
      FROM unnest(string_to_array(NULLIF(TRIM(query_params->>'exclude_gear'), ''), ',')) v;

    SELECT ST_AsMVT(tile_data.*, 'heatmap_lines', 4096, 'geom')
    INTO mvt
    FROM (
        SELECT
            hl.id,
            hl.activity_id::text AS activity_id,
            hl.sport_type,
            hl.sub_type,
            hl.activity_date,
            ST_AsMVTGeom(
                cleaned.geom_3857,
                bounds,
                4096,
                256,
                true
            ) AS geom
        FROM heatmap_lines hl
        CROSS JOIN LATERAL (
            SELECT ST_Collect(seg.geom ORDER BY seg.path[1]) AS geom_3857
            FROM (
                SELECT
                    (ds).path                  AS path,
                    (ds).geom                  AS geom,        -- already 3857
                    ST_Length((ds).geom)       AS len_m        -- 3857 units = meters
                FROM (
                    SELECT ST_DumpSegments(hl.geom_3857) AS ds  -- use pre-transformed column
                ) raw
            ) seg
            WHERE seg.len_m <= COALESCE(teleport_threshold, 2000)
        ) cleaned
        -- Bounding box filter: geom_3857 && bounds — both EPSG:3857, hits GIST index
        WHERE hl.geom_3857 && bounds
          AND cleaned.geom_3857 IS NOT NULL
          AND hl.user_id = user_filter
          AND skadia_sport_tuple_filter_matches(sport_filter, hl.sport_type, hl.sub_type)
          AND skadia_heatmap_modifier_filter_matches(query_params, hl.activity_id)
          AND skadia_heatmap_country_filter_matches(query_params, hl.activity_id)
          AND (sub_type_filter  IS NULL OR hl.sub_type   = ANY(string_to_array(sub_type_filter, ',')))
          AND (date_from        IS NULL OR hl.activity_date >= date_from)
          AND (date_to          IS NULL OR hl.activity_date <= date_to)
          -- Tag filter
          AND (include_tags_arr IS NULL OR hl.activity_id IN (
                SELECT activity_id FROM activity_tags WHERE tag_id = ANY(include_tags_arr)
              ))
          AND (exclude_tags_arr IS NULL OR hl.activity_id NOT IN (
                SELECT activity_id FROM activity_tags WHERE tag_id = ANY(exclude_tags_arr)
              ))
          -- Gear filter
          AND (include_gear_arr IS NULL OR hl.activity_id IN (
                SELECT aga.activity_id FROM activity_gear_assignments aga WHERE aga.gear_id = ANY(include_gear_arr) AND aga.role_key = 'primary'
              ))
          AND (exclude_gear_arr IS NULL OR hl.activity_id NOT IN (
                SELECT aga.activity_id FROM activity_gear_assignments aga WHERE aga.gear_id = ANY(exclude_gear_arr) AND aga.role_key = 'primary'
              ))
    ) tile_data
    WHERE tile_data.geom IS NOT NULL;

    RETURN COALESCE(mvt, ''::BYTEA);
END;
$function$;

CREATE OR REPLACE FUNCTION public.skadia_heatmap_track_lines(track geometry, teleport_threshold_m double precision DEFAULT 2000)
 RETURNS SETOF geometry
 LANGUAGE sql
 IMMUTABLE PARALLEL SAFE
AS $function$
    WITH pts AS (
        SELECT COALESCE(p.path[1], 1) AS part,
               (dp).path[1] AS idx,
               (dp).geom AS pt
        FROM ST_Dump(track) AS p
        CROSS JOIN LATERAL ST_DumpPoints(p.geom) AS dp
    ),
    with_dist AS (
        SELECT part, idx, pt,
               COALESCE(
                   ST_Distance(pt::geography,
                       LAG(pt) OVER (PARTITION BY part ORDER BY idx)::geography),
                   0
               ) AS prev_dist
        FROM pts
    ),
    grouped AS (
        SELECT part, idx, pt,
               SUM(CASE WHEN prev_dist > teleport_threshold_m THEN 1 ELSE 0 END)
                   OVER (PARTITION BY part ORDER BY idx) AS grp
        FROM with_dist
    )
    SELECT line
    FROM (
        SELECT part, grp, ST_MakeLine(pt ORDER BY idx) AS line
        FROM grouped
        GROUP BY part, grp
        HAVING COUNT(*) >= 2
    ) g
    ORDER BY part, grp
$function$;

DROP FUNCTION IF EXISTS skadia_heatmap_may_jump(geometry, double precision);
DROP FUNCTION IF EXISTS skadia_heatmap_planar_limit(geometry, double precision);
DROP FUNCTION IF EXISTS skadia_heatmap_simplify(geometry, double precision);
