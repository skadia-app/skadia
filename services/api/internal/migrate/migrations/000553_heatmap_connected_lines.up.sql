-- Heatmap tiles keep every line joined instead of cutting it into two-point
-- pieces. A tile only holds the part of a line that is visible in it, reduced
-- to what can be seen at its zoom level, so busy places load quickly.
--
-- The tile function and the code that saves heatmap lines now use one rule for
-- GPS jumps: two consecutive points further apart than the limit in real
-- metres, or on different sides of the date line.

-- Shortest planar length a distance of limit_m can have anywhere inside the
-- box of the track, in the units of its coordinates (SRID 3857: map metres,
-- which grow towards the poles; otherwise degrees). Every segment longer than
-- limit_m in real metres is longer than this value.
CREATE OR REPLACE FUNCTION skadia_heatmap_planar_limit(track geometry, limit_m double precision)
RETURNS double precision
LANGUAGE sql
IMMUTABLE
PARALLEL SAFE
AS $$
    SELECT CASE
        WHEN ST_SRID(track) = 3857 THEN
            limit_m * 0.996 * cosh(
                CASE
                    WHEN ST_YMin(b) <= 0 AND ST_YMax(b) >= 0 THEN 0
                    ELSE LEAST(abs(ST_YMin(b)), abs(ST_YMax(b)))
                END / 6378137.0)
        ELSE limit_m / 111700.0
    END
    FROM (SELECT Box2D(track)::box3d AS b OFFSET 0) box
$$;

-- Quick check for the tile function (SRID 3857): can two consecutive points be
-- more than limit_m apart? It may say yes without need, but never misses a
-- jump. A line that is very long for the limit counts as yes, because
-- ST_Segmentize would add millions of points to it.
CREATE OR REPLACE FUNCTION skadia_heatmap_may_jump(track geometry, limit_m double precision)
RETURNS boolean
LANGUAGE sql
IMMUTABLE
PARALLEL SAFE
AS $$
    SELECT CASE
        WHEN ST_Length(track) <= q.planar THEN false
        WHEN ST_Length(track) > q.planar * 1e6 THEN true
        ELSE (
            SELECT ST_NPoints(ST_Segmentize(r, q.planar / 2)) <> ST_NPoints(ST_Segmentize(r, 1e12))
            FROM (SELECT ST_RemoveRepeatedPoints(track, q.planar / 4) AS r OFFSET 0) thinned
        )
    END
    FROM (SELECT skadia_heatmap_planar_limit(track, limit_m) AS planar OFFSET 0) q
$$;

-- Splits a track (LineString or MultiLineString, SRID 4326 or 3857) into its
-- lines. Every part is split on its own, so lines never join two parts across
-- a masked gap, and a part is split again where two consecutive points are
-- more than teleport_threshold_m apart (GPS jumps) or more than 180 degrees of
-- longitude apart (the track crossed the date line). A part without a jump
-- stays unchanged, groups with fewer than two points are skipped.
--
-- MATERIALIZED keeps the limit of a part from being computed again for each of
-- its segments, which would take time with the square of the point count.
CREATE OR REPLACE FUNCTION skadia_heatmap_track_lines(
    track geometry,
    teleport_threshold_m double precision DEFAULT 2000
)
RETURNS SETOF geometry
LANGUAGE sql
IMMUTABLE
PARALLEL SAFE
AS $$
    WITH parts AS MATERIALIZED (
        SELECT COALESCE(p.path[1], 1) AS part,
               p.geom,
               skadia_heatmap_planar_limit(p.geom, teleport_threshold_m) AS planar,
               CASE WHEN ST_SRID(p.geom) = 3857 THEN 20037508.0 ELSE 180.0 END AS half_world
        FROM ST_Dump(track) p
        WHERE ST_NPoints(p.geom) >= 2
    ),
    checked AS (
        SELECT part, geom,
               CASE
                   WHEN ST_Length(geom) <= planar * 1e6
                       AND ST_NPoints(ST_Segmentize(geom, planar)) = ST_NPoints(ST_Segmentize(geom, 1e12))
                       THEN NULL
                   ELSE (
                       SELECT array_agg(s.path[1] ORDER BY s.path[1])
                       FROM ST_DumpSegments(geom) s
                       WHERE ST_Length(s.geom) > planar
                         AND (abs(ST_X(ST_StartPoint(s.geom)) - ST_X(ST_EndPoint(s.geom))) > half_world
                              OR ST_Distance(ST_Transform(ST_StartPoint(s.geom), 4326)::geography,
                                             ST_Transform(ST_EndPoint(s.geom), 4326)::geography) > teleport_threshold_m)
                   )
               END AS jumps
        FROM parts
    )
    SELECT line
    FROM (
        SELECT part, 0 AS grp, geom AS line
        FROM checked
        WHERE jumps IS NULL
        UNION ALL
        SELECT part, width_bucket(dp.path[1] - 1, jumps), ST_MakeLine(dp.geom ORDER BY dp.path[1])
        FROM checked
        CROSS JOIN LATERAL ST_DumpPoints(geom) dp
        WHERE jumps IS NOT NULL
        GROUP BY 1, 2
        HAVING count(*) >= 2
    ) l
    ORDER BY part, grp
$$;

-- Simplifies a line by at most the tolerance and by at most an eighth of its
-- own extent, so that small recordings stay visible on overview tiles.
CREATE OR REPLACE FUNCTION skadia_heatmap_simplify(line geometry, tolerance double precision)
RETURNS geometry
LANGUAGE sql
IMMUTABLE
PARALLEL SAFE
AS $$
    SELECT CASE
        WHEN tolerance > 0 THEN
            ST_Simplify(line, LEAST(tolerance, GREATEST(ST_XMax(b) - ST_XMin(b), ST_YMax(b) - ST_YMin(b)) / 8))
        ELSE line
    END
    FROM (SELECT Box2D(line)::box3d AS b OFFSET 0) box
$$;

-- CREATE OR REPLACE keeps the owner and the EXECUTE grants of the function.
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
    include_tags_arr    UUID[];
    exclude_tags_arr    UUID[];
    include_gear_arr    UUID[];
    exclude_gear_arr    UUID[];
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
    sport_filter        := NULLIF(TRIM(query_params->>'sport_type'), '');
    sub_type_filter     := NULLIF(TRIM(query_params->>'sub_type'), '');
    date_from           := NULLIF(TRIM(query_params->>'date_from'), '')::DATE;
    date_to             := NULLIF(TRIM(query_params->>'date_to'), '')::DATE;
    teleport_threshold  := NULLIF(TRIM(query_params->>'teleport_threshold_m'), '')::FLOAT8;

    -- Tag/Gear filter arrays (comma-separated UUIDs)
    SELECT array_agg(v::UUID) INTO include_tags_arr
      FROM unnest(string_to_array(NULLIF(TRIM(query_params->>'include_tags'), ''), ',')) v;
    SELECT array_agg(v::UUID) INTO exclude_tags_arr
      FROM unnest(string_to_array(NULLIF(TRIM(query_params->>'exclude_tags'), ''), ',')) v;
    SELECT array_agg(v::UUID) INTO include_gear_arr
      FROM unnest(string_to_array(NULLIF(TRIM(query_params->>'include_gear'), ''), ',')) v;
    SELECT array_agg(v::UUID) INTO exclude_gear_arr
      FROM unnest(string_to_array(NULLIF(TRIM(query_params->>'exclude_gear'), ''), ',')) v;

    -- One screen pixel at the tile's own zoom level.
    px := (ST_XMax(bounds) - ST_XMin(bounds)) / 512;
    -- Missing, NaN and infinite values mean 2000 m. Stored lines hold no
    -- longer gaps, so a higher limit would have no effect.
    limit_m := CASE WHEN teleport_threshold > '-Infinity' AND teleport_threshold < 'Infinity'
                    THEN LEAST(GREATEST(teleport_threshold, 100), 2000) ELSE 2000 END;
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
        FROM heatmap_lines hl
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
