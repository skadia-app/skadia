-- The owner can look at the map as others would see it: only released trips,
-- without the parts in active private zones. Nothing is stored for it.
SET LOCAL lock_timeout = '3s';

-- The one rule for maps: which of these recordings their owner has released.
-- The whole activity decides for its legs, which are private by default. A leg
-- only holds it back if its owner made that leg not public by hand, or hides
-- its map. Rules, and values from before their origin was recorded, do not count.
CREATE FUNCTION public.skadia_map_released(owner_id uuid, recordings uuid[])
RETURNS SETOF uuid
LANGUAGE sql STABLE PARALLEL SAFE
AS $$
SELECT r.id FROM unnest(recordings) r(id)
JOIN public.activities a ON a.id = r.id AND a.user_id = owner_id
JOIN public.activities w ON w.id = COALESCE(a.parent_id, a.id) AND w.user_id = owner_id
WHERE w.visibility = 'public' AND w.hide_map IS FALSE
  AND NOT EXISTS (
      SELECT FROM public.activities leg WHERE leg.parent_id = w.id
        AND (leg.hide_map IS NOT FALSE OR leg.visibility IS DISTINCT FROM 'public' AND 'visibility' = ANY(leg.manual_fields))
  )
$$;

-- What the owner's map draws for these candidates, and whether others may see
-- it. Both the drawn and the main recording have to be released. No other
-- device takes the place of one that is not.
CREATE FUNCTION public.skadia_map_shared_matches(owner_id uuid, candidates uuid[], params json)
RETURNS TABLE(activity_id uuid, outing_id uuid, shared boolean)
LANGUAGE sql STABLE PARALLEL SAFE
SET plan_cache_mode = force_custom_plan
AS $$
WITH drawn AS MATERIALIZED (
    SELECT * FROM public.skadia_map_matches(owner_id, candidates, params, true)
), released AS MATERIALIZED (
    SELECT id FROM public.skadia_map_released(owner_id, ARRAY(SELECT top_id FROM drawn UNION SELECT outing_id FROM drawn)) id
)
SELECT d.activity_id, d.outing_id,
       d.top_id IN (SELECT id FROM released) AND d.outing_id IN (SELECT id FROM released)
FROM drawn d
$$;

-- One tile of the owner's map, or of the same map as others see it.
CREATE FUNCTION public.skadia_map_tile(owner_id uuid, z integer, x integer, y integer, params json, for_others boolean)
 RETURNS bytea
 LANGUAGE plpgsql
 STABLE PARALLEL SAFE
 SET search_path TO 'pg_catalog', 'public', 'pg_temp'
 SET plan_cache_mode TO 'force_custom_plan'
AS $function$
DECLARE
    bounds              GEOMETRY;
    candidates          UUID[];
    drawn               UUID[];
    mvt                 BYTEA;
    px                  FLOAT8;
    limit_m             FLOAT8;
    tolerance           FLOAT8;
    visible             GEOMETRY;
    check_area          GEOMETRY;
    hidden              GEOMETRY;
BEGIN
    IF for_others IS NULL THEN
        RAISE null_value_not_allowed USING MESSAGE = 'for_others is missing';
    END IF;
    IF for_others THEN
        -- Zones that cannot be read look like no zones. Never draw then.
        IF row_security_active('public.user_privacy_zones')
           AND NULLIF(current_setting('app.current_user_id', true), '')::uuid IS DISTINCT FROM owner_id THEN
            RAISE insufficient_privilege USING MESSAGE = 'the private zones of this account cannot be read';
        END IF;
    END IF;

    bounds              := ST_TileEnvelope(z, x, y);  -- result is EPSG:3857
    -- One screen pixel at the tile's own zoom level.
    px := (ST_XMax(bounds) - ST_XMin(bounds)) / 512;
    limit_m := public.skadia_map_jump_limit(params);
    tolerance := px * CASE WHEN z >= 9 THEN 0.125 ELSE 0.25 END;
    -- 32 px margin (512 of 8192 units) for the glow of lines next to the tile,
    -- plus rounding.
    visible := ST_Expand(bounds, 35 * px);
    -- Jumps are looked for in a wider area: it must reach further than limit_m
    -- beyond the drawn one, or a jump cut at its edge looks shorter than it is.
    check_area := ST_Expand(visible,
        limit_m * 1.02 * cosh(GREATEST(abs(ST_YMin(visible)), abs(ST_YMax(visible))) / 6378137.0));

    -- Decide which devices to draw using the entire outing, even when
    -- its chosen track lies in a different tile.
    SELECT array_agg(DISTINCT h.activity_id) INTO candidates
    FROM public.heatmap_lines h
    -- With no statistics an equality index on the owner looks like one
    -- row. Keep the spatial lookup for detail tiles, and let overview
    -- tiles use the account index. A custom plan folds the zoom branch.
    WHERE h.geom_3857 && visible AND h.activity_id IS NOT NULL
      AND CASE WHEN z >= 9 THEN h.user_id IS NOT DISTINCT FROM owner_id ELSE h.user_id = owner_id END;
    IF candidates IS NULL THEN
        RETURN ''::bytea;
    END IF;

    IF for_others THEN
        SELECT array_agg(m.activity_id) INTO drawn
        FROM public.skadia_map_shared_matches(owner_id, candidates, params) m WHERE m.shared;
    ELSE
        SELECT array_agg(m.activity_id) INTO drawn
        FROM public.skadia_map_matches(owner_id, candidates, params, true) m;
    END IF;
    IF drawn IS NULL THEN
        RETURN ''::bytea;
    END IF;

    IF for_others THEN
        -- A long edge is straight in degrees, but not on the map.
        SELECT ST_Collect(zone.geom) INTO hidden
        FROM ST_Dump(public.skadia_privacy_zones_geom(owner_id)) part
        CROSS JOIN LATERAL (SELECT ST_Transform(ST_Segmentize(part.geom, 0.005), 3857) AS geom) zone
        WHERE zone.geom && visible;
    END IF;

    -- MATERIALIZED: the planner would otherwise compute every geometry twice.
    WITH tile_rows AS MATERIALIZED (
        SELECT
            hl.id,
            hl.activity_id::text AS activity_id,
            hl.sport_type,
            hl.sub_type,
            hl.activity_date,
            ST_AsMVTGeom(
                CASE WHEN ST_Intersects(s.line, hidden) THEN ST_Difference(s.line, hidden) ELSE s.line END,
                bounds, 8192, 512, true) AS geom
        FROM (
            -- OFFSET 0: the cost of clipping hides the cost of the scan, and
            -- the planner would walk the whole table in the order of its ids.
            SELECT * FROM public.heatmap_lines
            WHERE geom_3857 && visible
              AND CASE WHEN z >= 9 THEN user_id IS NOT DISTINCT FROM owner_id ELSE user_id = owner_id END
              AND activity_id = ANY(drawn)
            OFFSET 0
        ) hl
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
        -- Cut after this step: a simplified line can cross the edge of a zone.
        CROSS JOIN LATERAL (
            SELECT CASE WHEN c.may_split AND skadia_heatmap_may_jump(p.piece, limit_m)
                        THEN (SELECT ST_Collect(skadia_heatmap_simplify(l.geom, tolerance))
                              FROM skadia_heatmap_track_lines(p.piece, limit_m) AS l(geom))
                        ELSE skadia_heatmap_simplify(p.piece, tolerance) END AS line OFFSET 0
        ) s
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

-- Only the account itself may ask. The tile function of the owner's map runs
-- as the owner of the database.
REVOKE ALL ON FUNCTION public.skadia_map_released(uuid, uuid[]), public.skadia_map_shared_matches(uuid, uuid[], json),
    public.skadia_map_tile(uuid, integer, integer, integer, json, boolean) FROM PUBLIC;
INSERT INTO skadia_rules.routine (signature, callers) VALUES
    ('public.skadia_map_released(uuid,uuid[])', '{account}'),
    ('public.skadia_map_shared_matches(uuid,uuid[],json)', '{account}'),
    ('public.skadia_map_tile(uuid,integer,integer,integer,json,boolean)', '{account}');

CREATE OR REPLACE FUNCTION public.heatmap_lines_mvt(z integer, x integer, y integer, query_params json DEFAULT '{}'::json)
 RETURNS bytea
 LANGUAGE plpgsql
 STABLE PARALLEL SAFE SECURITY DEFINER
 SET search_path TO 'pg_catalog', 'public', 'pg_temp'
 SET plan_cache_mode TO 'force_custom_plan'
AS $function$
DECLARE
    user_filter UUID;
BEGIN
    user_filter := CASE
        WHEN TRIM(query_params->>'user_id') ~* '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
        THEN TRIM(query_params->>'user_id')::UUID
    END;
    -- Per-user source requires user_id: a missing or malformed id yields an
    -- empty tile, never the data of all users.
    IF user_filter IS NULL THEN
        RETURN ''::BYTEA;
    END IF;
    RETURN public.skadia_map_tile(user_filter, z, x, y, query_params, false);
END;
$function$;
