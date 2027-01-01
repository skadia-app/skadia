SET LOCAL lock_timeout = '3s';

-- Restore the previous tile reader before removing the shared filter.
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

DROP FUNCTION public.skadia_map_matches(uuid, uuid[], json, boolean);
DROP FUNCTION public.skadia_map_recordings(uuid, uuid[]);
DELETE FROM skadia_rules.routine WHERE signature IN (
    'public.skadia_map_recordings(uuid,uuid[])', 'public.skadia_map_matches(uuid,uuid[],json,boolean)'
);

-- Older tiles trust every stored line. Keep only the rows their writer
-- could produce, including the previous treatment of multisport legs.
LOCK TABLE public.heatmap_lines IN SHARE ROW EXCLUSIVE MODE;
DELETE FROM public.heatmap_lines h WHERE NOT EXISTS (
    SELECT FROM public.skadia_counted_activities c
    JOIN public.activities a ON a.id = c.activity_id AND a.user_id = c.user_id
    WHERE c.activity_id = h.activity_id AND c.user_id = h.user_id
      AND c.in_heatmap AND a.has_gps AND NOT a.is_virtual
);
DELETE FROM public.terra_incognita_cache;
