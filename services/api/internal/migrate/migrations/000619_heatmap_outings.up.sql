-- Whether a recording belongs on the owner's map is decided when it is read.
-- Membership is independent of storage: a recording without a line can supply
-- a tag or be the primary that determines the filters of the outing.
SET LOCAL lock_timeout = '3s';

-- The one rule for the owner's map. It returns all recordings of the outings
-- that the candidates belong to, each with its device (top_id), its outing and
-- whether its lines may be shown. Tiles, searches and explored area use it.
CREATE FUNCTION public.skadia_map_recordings(owner_id uuid, candidates uuid[])
RETURNS TABLE(activity_id uuid, top_id uuid, outing_id uuid, permitted boolean, started_at timestamptz,
              sport_type text, sub_type text, is_electric boolean, is_commute boolean, countries text[])
LANGUAGE plpgsql STABLE PARALLEL SAFE
SET plan_cache_mode = force_custom_plan SET enable_mergejoin = off
-- Statistics from before an import make the tables look empty. Reading a whole
-- index then seems as cheap as one key. A bitmap scan always needs the key.
SET enable_indexscan = off
AS $$
#variable_conflict use_column
DECLARE
    ids uuid[];
    groups uuid[];
    others uuid[];
BEGIN
    SELECT array_agg(DISTINCT COALESCE(a.parent_id, a.id)) INTO ids FROM public.activities a WHERE a.id = ANY(candidates);
    -- Groups of an earlier version can have a leg as member or primary.
    SELECT ids || array_agg(a.id) INTO ids FROM public.activities a WHERE a.parent_id = ANY(ids);
    SELECT array_agg(DISTINCT m.group_id) INTO groups
    FROM (SELECT group_id FROM public.recording_group_members WHERE activity_id = ANY(ids) OFFSET 0) m;
    IF groups IS NOT NULL THEN
        SELECT array_agg(DISTINCT COALESCE(a.parent_id, a.id)) INTO others FROM public.activities a
        WHERE a.id = ANY(ARRAY(SELECT m.activity_id FROM public.recording_group_members m WHERE m.group_id = ANY(groups)
                               UNION SELECT g.primary_activity_id FROM public.recording_groups g WHERE g.id = ANY(groups)
                               EXCEPT SELECT unnest(ids)));
        IF others IS NOT NULL THEN
            SELECT others || array_agg(a.id) INTO others FROM public.activities a WHERE a.parent_id = ANY(others);
            ids := ARRAY(SELECT unnest(ids) UNION SELECT unnest(others));
        END IF;
    END IF;
    -- Start from arrays of known length and look up each row by its key. That
    -- keeps the plan the same for an account without statistics.
    RETURN QUERY
    WITH outings AS MATERIALIZED (
        -- All secondaries of a group have the same outing, so ask for one.
        SELECT g.id, o.outing_id
        FROM unnest(groups) g(id)
        CROSS JOIN LATERAL (
            SELECT c.outing_id FROM public.recording_group_members m
            CROSS JOIN LATERAL (
                SELECT * FROM public.skadia_activity_contributions
                WHERE activity_id = m.activity_id AND user_id IS NOT DISTINCT FROM owner_id OFFSET 0
            ) c
            WHERE m.group_id = g.id AND c.is_secondary AND c.outing_id <> c.top_id
            LIMIT 1
        ) o
    ), members AS MATERIALIZED (
        SELECT m.activity_id, o.outing_id FROM outings o
        CROSS JOIN LATERAL (SELECT activity_id FROM public.recording_group_members WHERE group_id = o.id OFFSET 0) m
    ), facts AS MATERIALIZED (
        SELECT id, parent_id, has_gps, is_virtual, started_at, sport_type, sub_type, is_electric, is_commute, visited_country_codes
        FROM public.activities WHERE id = ANY(ids)
    ), records AS (
        SELECT r.activity_id, r.top_id, COALESCE(o.outing_id, r.top_id) AS outing_id, r.is_secondary, r.excluded_heatmap,
               a.has_gps, a.is_virtual, a.started_at, a.sport_type, a.sub_type, a.is_electric, a.is_commute, a.visited_country_codes,
               -- A virtual leg is always excluded and says nothing about the
               -- track. The recordings leave out sources fused into a whole.
               a.parent_id IS NOT NULL AND a.sport_type <> 'transition' AND r.excluded_heatmap AND NOT a.is_virtual AS blocks
        FROM unnest(ids) seed(id)
        CROSS JOIN LATERAL (
            SELECT * FROM public.skadia_activity_recordings
            WHERE activity_id = seed.id AND user_id IS NOT DISTINCT FROM owner_id OFFSET 0
        ) r
        JOIN facts a ON a.id = seed.id
        LEFT JOIN members o ON o.activity_id = r.top_id AND r.is_secondary
    ), judged AS (
        SELECT f.*,
               bool_or(blocks) OVER (PARTITION BY outing_id, top_id) AS leg_excluded,
               bool_or(blocks AND top_id = outing_id) OVER trip AS primary_leg_excluded,
               bool_or(activity_id = outing_id AND NOT is_secondary AND NOT excluded_heatmap AND NOT is_virtual) OVER trip AS primary_ok
        FROM records f
        WINDOW trip AS (PARTITION BY outing_id)
    )
    SELECT j.activity_id, j.top_id, j.outing_id,
           -- A primary without GPS still identifies the outing, a hidden,
           -- foreign, virtual or excluded one does not. A whole track, also
           -- that of a substitute, would bring back an excluded leg.
           has_gps AND NOT is_virtual AND NOT excluded_heatmap
           AND (NOT is_secondary OR (j.outing_id <> j.top_id AND primary_ok))
           AND NOT (j.activity_id = j.top_id AND leg_excluded)
           AND NOT (is_secondary AND primary_leg_excluded),
           j.started_at, j.sport_type, j.sub_type, j.is_electric, j.is_commute, j.visited_country_codes
    FROM judged j;
END
$$;

-- Chooses the recordings that match the filters of the map. Tags count for the
-- whole outing, the other filters for its primary and the legs of that. To draw,
-- only the matching recordings of one device per outing are returned. A search
-- gets every permitted recording of a matching outing; fits tells which ones
-- match themselves, the others can only prove where a whole track may be shown.
CREATE FUNCTION public.skadia_map_matches(owner_id uuid, candidates uuid[], params json, draw boolean)
RETURNS TABLE(activity_id uuid, outing_id uuid, top_id uuid, fits boolean)
LANGUAGE sql STABLE PARALLEL SAFE
SET plan_cache_mode = force_custom_plan
AS $$
WITH filters AS MATERIALIZED (
    SELECT trim(params->>'sport_type') AS sport,
           string_to_array(NULLIF(trim(params->>'sub_type'), ''), ',') AS subs,
           NULLIF(trim(params->>'is_electric'), '')::boolean AS electric,
           NULLIF(trim(params->>'is_commute'), '')::boolean AS commute,
           NULLIF(trim(params->>'date_from'), '')::date AS since,
           NULLIF(trim(params->>'date_to'), '')::date AS until_day,
           string_to_array(NULLIF(trim(params->>'include_tags'), ''), ',')::uuid[] AS tags_in,
           string_to_array(NULLIF(trim(params->>'exclude_tags'), ''), ',')::uuid[] AS tags_out,
           string_to_array(NULLIF(trim(params->>'include_gear'), ''), ',')::uuid[] AS gear_in,
           string_to_array(NULLIF(trim(params->>'exclude_gear'), ''), ',')::uuid[] AS gear_out,
           NULLIF(trim(params->>'country_codes'), '') IS NOT NULL AS by_country
), records AS MATERIALIZED (
    SELECT * FROM public.skadia_map_recordings(owner_id, candidates)
), lined AS MATERIALIZED (
    SELECT h.activity_id, min(h.activity_date) AS day FROM public.heatmap_lines h
    WHERE h.activity_id = ANY(ARRAY(SELECT activity_id FROM records)) AND h.user_id IS NOT DISTINCT FROM owner_id
    GROUP BY h.activity_id
), sports AS MATERIALIZED (
    -- Few distinct values, and the shared rule is slow to call.
    SELECT r.sport_type, r.sub_type,
           (f.sport IS NULL OR public.skadia_sport_tuple_filter_matches(f.sport, r.sport_type, r.sub_type))
           AND (f.subs IS NULL OR r.sub_type = ANY(f.subs)) AS ok
    FROM (SELECT DISTINCT sport_type, sub_type FROM records) r CROSS JOIN filters f
), countries AS MATERIALIZED (
    SELECT r.countries, public.skadia_heatmap_country_filter_matches(params, r.example) AS ok
    FROM (
        SELECT countries, (array_agg(activity_id))[1] AS example FROM records
        WHERE activity_id = outing_id GROUP BY countries
    ) r
    WHERE (SELECT by_country FROM filters)
), tagged AS MATERIALIZED (
    SELECT at.activity_id, bool_or(at.tag_id = ANY(f.tags_in)) AS included, bool_or(at.tag_id = ANY(f.tags_out)) AS excluded
    FROM filters f
    JOIN public.tags t ON t.id = ANY(f.tags_in || f.tags_out) AND t.user_id = owner_id
    JOIN public.activity_tags at ON at.tag_id = t.id
    GROUP BY at.activity_id
), parts AS (
    SELECT r.activity_id, r.top_id, r.outing_id, r.started_at,
           r.activity_id = r.top_id AS whole, r.top_id = r.outing_id AS main,
           r.activity_id <> r.top_id AND r.sport_type <> 'transition' AS leg,
           r.permitted AND l.activity_id IS NOT NULL AS available,
           s.ok IS TRUE AS sport_ok,
           (s.ok AND (f.electric IS NULL OR r.is_electric = f.electric)
             AND (f.gear_in IS NULL AND f.gear_out IS NULL OR r.top_id = r.outing_id AND (
                 SELECT (f.gear_in IS NULL OR COALESCE(bool_or(g.id = ANY(f.gear_in)), false))
                        AND (f.gear_out IS NULL OR NOT COALESCE(bool_or(g.id = ANY(f.gear_out)), false))
                 FROM public.activity_gear_assignments ga JOIN public.gear g ON g.id = ga.gear_id AND g.user_id = owner_id
                 WHERE ga.activity_id = r.activity_id AND ga.role_key = 'primary'
             ))) IS TRUE AS part_ok,
           (r.activity_id = r.outing_id
             AND (f.commute IS NULL OR r.is_commute = f.commute)
             AND (NOT f.by_country OR c.ok)
             AND (f.since IS NULL OR COALESCE(l.day, r.started_at::date) >= f.since)
             AND (f.until_day IS NULL OR COALESCE(l.day, r.started_at::date) <= f.until_day)) IS TRUE AS outing_ok,
           f.tags_in IS NULL OR t.included IS TRUE AS included,
           t.excluded IS TRUE AS excluded
    FROM records r CROSS JOIN filters f
    LEFT JOIN lined l ON l.activity_id = r.activity_id
    LEFT JOIN sports s ON s.sport_type = r.sport_type AND COALESCE(s.sub_type, '') = COALESCE(r.sub_type, '')
        AND (s.sub_type IS NULL) = (r.sub_type IS NULL)
    LEFT JOIN countries c ON c.countries = r.countries
    LEFT JOIN tagged t ON t.activity_id = r.activity_id
), devices AS (
    SELECT p.*,
           bool_or(whole AND available) OVER device AS whole_available,
           bool_or(available) OVER device AS any_available,
           max(started_at) FILTER (WHERE whole) OVER device AS device_start,
           -- The whole track stands for its legs if all sport legs match, or
           -- if it matches itself and no matching leg has a track. Other
           -- devices always show their whole track.
           NOT main OR COALESCE(bool_and(part_ok) FILTER (WHERE leg) OVER device, false)
             OR (bool_or(whole AND part_ok) OVER device
                 AND NOT COALESCE(bool_or(part_ok AND available) FILTER (WHERE leg) OVER device, false)) AS whole_fits,
           bool_or(outing_ok) OVER trip AND bool_or(included) OVER trip AND NOT bool_or(excluded) OVER trip
             AND bool_or(main AND part_ok) OVER trip AS trip_ok
    FROM parts p
    WINDOW trip AS (PARTITION BY outing_id), device AS (PARTITION BY outing_id, top_id)
), choices AS (
    SELECT d.*,
           first_value(top_id) OVER (PARTITION BY outing_id ORDER BY any_available DESC, main DESC, device_start, top_id) AS chosen
    FROM devices d WHERE trip_ok
)
SELECT c.activity_id, c.outing_id, c.top_id, v.fits
FROM choices c
CROSS JOIN LATERAL (
    SELECT CASE WHEN draw THEN top_id = chosen AND CASE WHEN whole THEN whole_fits
                    ELSE (NOT main OR part_ok) AND NOT (whole_available AND whole_fits) END
                ELSE sport_ok AND CASE WHEN whole THEN whole_fits ELSE NOT main OR part_ok END END AS fits
) v
WHERE c.available AND (v.fits OR NOT draw)
$$;

-- Only the account itself may ask. The tile function runs as its owner.
REVOKE ALL ON FUNCTION public.skadia_map_recordings(uuid, uuid[]), public.skadia_map_matches(uuid, uuid[], json, boolean) FROM PUBLIC;
INSERT INTO skadia_rules.routine (signature, callers) VALUES
    ('public.skadia_map_recordings(uuid,uuid[])', '{account}'),
    ('public.skadia_map_matches(uuid,uuid[],json,boolean)', '{account}');

-- Keep the existing owner, grants, projection, clipping and feature order.
CREATE OR REPLACE FUNCTION public.heatmap_lines_mvt(z integer, x integer, y integer, query_params json DEFAULT '{}'::json)
 RETURNS bytea
 LANGUAGE plpgsql
 STABLE PARALLEL SAFE SECURITY DEFINER
 SET search_path TO 'pg_catalog', 'public', 'pg_temp'
 SET plan_cache_mode TO 'force_custom_plan'
AS $function$
DECLARE
    bounds              GEOMETRY;
    user_filter         UUID;
    candidates          UUID[];
    drawn               UUID[];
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

    -- Decide which devices to draw using the entire outing, even when
    -- its chosen track lies in a different tile.
    SELECT array_agg(DISTINCT h.activity_id) INTO candidates
    FROM public.heatmap_lines h
    -- With no statistics an equality index on the owner looks like one
    -- row. Keep the spatial lookup for detail tiles, and let overview
    -- tiles use the account index. A custom plan folds the zoom branch.
    WHERE h.geom_3857 && visible AND h.activity_id IS NOT NULL
      AND CASE WHEN z >= 9 THEN h.user_id IS NOT DISTINCT FROM user_filter ELSE h.user_id = user_filter END;
    IF candidates IS NULL THEN
        RETURN ''::bytea;
    END IF;

    SELECT array_agg(m.activity_id) INTO drawn
    FROM public.skadia_map_matches(user_filter, candidates, query_params, true) m;
    IF drawn IS NULL THEN
        RETURN ''::bytea;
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
                CASE WHEN c.may_split AND skadia_heatmap_may_jump(p.piece, limit_m)
                     THEN (SELECT ST_Collect(skadia_heatmap_simplify(l.geom, tolerance))
                           FROM skadia_heatmap_track_lines(p.piece, limit_m) AS l(geom))
                     ELSE skadia_heatmap_simplify(p.piece, tolerance) END,
                bounds, 8192, 512, true) AS geom
        FROM (
            -- OFFSET 0: the cost of clipping hides the cost of the scan, and
            -- the planner would walk the whole table in the order of its ids.
            SELECT * FROM public.heatmap_lines
            WHERE geom_3857 && visible
              AND CASE WHEN z >= 9 THEN user_id IS NOT DISTINCT FROM user_filter ELSE user_id = user_filter END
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

-- Fill in missing lines. Lock the activities without any, then their accounts,
-- then the line store. Nobody can store or remove lines after that.
CREATE TEMP TABLE _map_backfill ON COMMIT DROP AS
SELECT a.id, a.user_id FROM public.activities a
WHERE a.has_gps AND NOT a.is_virtual
  AND EXISTS (SELECT FROM public.activity_tracks t WHERE t.activity_id = a.id AND t.track_full IS NOT NULL)
  AND NOT EXISTS (SELECT FROM public.heatmap_lines h WHERE h.activity_id = a.id)
ORDER BY a.id FOR KEY SHARE OF a;

SELECT FROM public.users WHERE id IN (SELECT user_id FROM _map_backfill)
ORDER BY id FOR KEY SHARE;

LOCK TABLE public.heatmap_lines IN SHARE ROW EXCLUSIVE MODE;

-- A writer of an earlier version may have removed the lines of another
-- recording in the meantime. Add it without waiting, which would be out of
-- order now. Whoever holds such a row is about to delete it or its account.
INSERT INTO _map_backfill
SELECT a.id, a.user_id FROM public.activities a JOIN public.users u ON u.id = a.user_id
WHERE a.has_gps AND NOT a.is_virtual
  AND EXISTS (SELECT FROM public.activity_tracks t WHERE t.activity_id = a.id AND t.track_full IS NOT NULL)
  AND NOT EXISTS (SELECT FROM public.heatmap_lines h WHERE h.activity_id = a.id)
  AND NOT EXISTS (SELECT FROM _map_backfill b WHERE b.id = a.id)
ORDER BY a.id FOR KEY SHARE OF a, u SKIP LOCKED;

INSERT INTO public.heatmap_lines (user_id, activity_id, sport_type, sub_type, geom, geom_3857, activity_date)
SELECT a.user_id, a.id, a.sport_type, a.sub_type, l.geom, ST_Transform(l.geom, 3857), a.started_at::date
FROM _map_backfill b JOIN public.activities a ON a.id = b.id AND a.user_id = b.user_id
JOIN public.activity_tracks t ON t.activity_id = a.id AND t.track_full IS NOT NULL
CROSS JOIN LATERAL public.skadia_heatmap_track_lines(t.track_full) WITH ORDINALITY l(geom, n)
WHERE a.has_gps AND NOT a.is_virtual AND NOT EXISTS (
    SELECT FROM public.heatmap_lines h WHERE h.activity_id = a.id AND h.user_id = a.user_id
)
ORDER BY a.id, l.n;

DELETE FROM public.terra_incognita_cache;
