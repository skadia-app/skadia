-- activity_tracks.track_public holds the track with active privacy zones cut
-- out. A zone in the middle of a route (or a route that passes a zone more
-- than once) leaves several outside parts, so the column becomes a
-- MultiLineString. A fully masked track is stored as MULTILINESTRING EMPTY,
-- never NULL, so COALESCE(track_public, track_full) cannot fall back to the
-- unmasked track while a zone is active. NULL means "no active zone".
--
-- The masking and the heatmap decomposition live in SQL functions so the API
-- and this migration's repair use the same rules.

-- Heatmap rows of activities that already had a track_public may have been
-- built from a truncated masked track; remember them before the rewrite.
CREATE TEMP TABLE _track_public_heatmap_rebuild ON COMMIT DROP AS
SELECT activity_id
FROM activity_tracks
WHERE track_public IS NOT NULL;

ALTER TABLE activity_tracks
    ALTER COLUMN track_public TYPE geometry(MultiLineString, 4326)
    USING ST_Multi(track_public);

-- Union of a user's active privacy zones (circle zones buffered in metres on
-- the geography, polygon zones as drawn). A drawn polygon that is not valid
-- (for example self-intersecting) is repaired first, so one such zone cannot
-- make masking fail. NULL when the user has no active zone.
CREATE OR REPLACE FUNCTION skadia_privacy_zones_geom(p_user_id uuid)
RETURNS geometry
LANGUAGE sql
STABLE
PARALLEL SAFE
AS $$
    SELECT ST_Union(
        ST_CollectionExtract(
            ST_MakeValid(
                CASE
                    WHEN z.zone_type = 'polygon' AND z.polygon IS NOT NULL
                        THEN z.polygon
                    ELSE ST_Buffer(z.center::geography, z.radius_m)::geometry
                END
            ),
            3
        )
    )
    FROM user_privacy_zones z
    WHERE z.user_id = p_user_id
      AND z.is_active = true
$$;

-- Removes the parts of a LineString track that lie inside zones and returns
-- the remaining parts as a MultiLineString in recording order.
--
-- The track is masked segment by segment instead of with one overlay of the
-- whole track: an overlay nodes the track at every self-crossing and merges
-- overlapping passages (out-and-back on the same road), which loses the
-- recording order and the repeated passages. Here a segment outside every
-- zone is kept as is, a segment covered by a zone is dropped, and only a
-- segment that crosses a zone boundary is clipped. Two pieces are joined into
-- one part only where the first ends at an original vertex and the next
-- starts at that same vertex on the following segment; a masked gap always
-- starts a new part, so no part bridges a zone.
--
-- Returns MULTILINESTRING EMPTY when nothing remains, the whole track as a
-- MultiLineString when zones is NULL, empty or not touched, and NULL for a
-- NULL track. Any other input than a LineString is rejected.
CREATE OR REPLACE FUNCTION skadia_privacy_mask_track(track geometry, zones geometry)
RETURNS geometry
LANGUAGE plpgsql
IMMUTABLE
PARALLEL SAFE
AS $$
DECLARE
    masked geometry;
BEGIN
    IF track IS NULL THEN
        RETURN NULL;
    END IF;
    IF GeometryType(track) <> 'LINESTRING' THEN
        RAISE EXCEPTION 'skadia_privacy_mask_track: track must be a LineString, got %', GeometryType(track);
    END IF;
    IF zones IS NULL OR ST_IsEmpty(zones) OR NOT ST_Intersects(track, zones) THEN
        RETURN ST_Multi(track);
    END IF;

    WITH pts AS (
        SELECT (dp).path[1] AS i, (dp).geom AS pt
        FROM ST_DumpPoints(track) AS dp
    ),
    segs AS (
        -- cls 0: outside every zone, 1: covered by a zone,
        -- 2: crosses a zone boundary.
        SELECT i, pt, nxt, seg,
               CASE
                   WHEN NOT ST_Intersects(seg, zones) THEN 0
                   WHEN ST_CoveredBy(seg, zones) THEN 1
                   ELSE 2
               END AS cls
        FROM (
            SELECT i, pt, nxt, ST_MakeLine(pt, nxt) AS seg
            FROM (SELECT i, pt, LEAD(pt) OVER (ORDER BY i) AS nxt FROM pts) s
            WHERE nxt IS NOT NULL
        ) s
    ),
    outside_runs AS (
        -- Consecutive outside segments share an island number.
        SELECT i, pt, nxt,
               i - ROW_NUMBER() OVER (ORDER BY i) AS island
        FROM segs
        WHERE cls = 0
    ),
    elements AS (
        -- An outside run as one line through its original vertices.
        SELECT MIN(i) AS first_i, MAX(i) AS last_i, 0::float8 AS k,
               true AS starts_at_vertex, true AS ends_at_vertex,
               ST_MakeLine(array_agg(pt ORDER BY i) || (array_agg(nxt ORDER BY i DESC))[1]) AS g
        FROM outside_runs
        GROUP BY island
        UNION ALL
        -- The outside pieces of a boundary segment, oriented and ordered
        -- along the segment.
        SELECT s.i, s.i, LEAST(p.a, p.b),
               ST_StartPoint(p.g) = s.pt, ST_EndPoint(p.g) = s.nxt,
               p.g
        FROM segs s
        CROSS JOIN LATERAL (
            SELECT CASE WHEN o.a <= o.b THEN o.g ELSE ST_Reverse(o.g) END AS g, o.a, o.b
            FROM (
                SELECT d.geom AS g,
                       ST_LineLocatePoint(s.seg, ST_StartPoint(d.geom)) AS a,
                       ST_LineLocatePoint(s.seg, ST_EndPoint(d.geom)) AS b
                FROM ST_Dump(ST_CollectionExtract(ST_Difference(s.seg, zones), 2)) AS d
                WHERE NOT ST_IsEmpty(d.geom)
            ) o
        ) p
        WHERE s.cls = 2
    ),
    chained AS (
        SELECT first_i, k, g,
               SUM(CASE
                       WHEN prev_ends_at_vertex AND starts_at_vertex AND first_i = prev_last_i + 1 THEN 0
                       ELSE 1
                   END) OVER (ORDER BY first_i, k) AS part
        FROM (
            SELECT first_i, k, g, starts_at_vertex,
                   COALESCE(LAG(ends_at_vertex) OVER (ORDER BY first_i, k), false) AS prev_ends_at_vertex,
                   LAG(last_i) OVER (ORDER BY first_i, k) AS prev_last_i
            FROM elements
        ) q
    ),
    parts AS (
        SELECT part, ST_MakeLine(g ORDER BY first_i, k) AS line
        FROM chained
        GROUP BY part
    )
    SELECT ST_Multi(ST_Collect(line ORDER BY part))
    INTO masked
    FROM parts
    WHERE ST_Length(line) > 0;

    RETURN COALESCE(masked, ST_SetSRID(ST_GeomFromText('MULTILINESTRING EMPTY'), ST_SRID(track)));
END
$$;

-- Splits a track (LineString or MultiLineString) into the lines stored in
-- heatmap_lines and sampled into heatmap_points. Every part is split on its
-- own, so lines never join two parts across a masked gap, and a part is split
-- again where two consecutive points are more than teleport_threshold_m apart
-- (GPS jumps). Groups with fewer than two points are skipped.
CREATE OR REPLACE FUNCTION skadia_heatmap_track_lines(
    track geometry,
    teleport_threshold_m double precision DEFAULT 2000
)
RETURNS SETOF geometry
LANGUAGE sql
IMMUTABLE
PARALLEL SAFE
AS $$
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
$$;

-- Repair stored data: re-mask every track of a user with an active zone and
-- clear track_public of users without one.
CREATE TEMP TABLE _track_public_zone_users ON COMMIT DROP AS
SELECT u.user_id, skadia_privacy_zones_geom(u.user_id) AS geom
FROM (SELECT DISTINCT user_id FROM user_privacy_zones WHERE is_active = true) u;

UPDATE activity_tracks t
SET track_public = skadia_privacy_mask_track(t.track_full, z.geom)
FROM activities a
JOIN _track_public_zone_users z ON z.user_id = a.user_id
WHERE a.id = t.activity_id;

UPDATE activity_tracks t
SET track_public = NULL
WHERE t.track_public IS NOT NULL
  AND NOT EXISTS (
      SELECT 1
      FROM activities a
      JOIN _track_public_zone_users z ON z.user_id = a.user_id
      WHERE a.id = t.activity_id
  );

-- Heatmap rows of tracks that touch an active zone may contain masked parts
-- (they were built from the full track when masking failed) or miss outside
-- parts; rebuild them together with the activities remembered above.
INSERT INTO _track_public_heatmap_rebuild (activity_id)
SELECT t.activity_id
FROM activity_tracks t
JOIN activities a ON a.id = t.activity_id
JOIN _track_public_zone_users z ON z.user_id = a.user_id
WHERE t.track_full IS NOT NULL
  AND ST_Intersects(t.track_full, z.geom);

CREATE TEMP TABLE _track_public_heatmap_lines ON COMMIT DROP AS
SELECT a.id AS activity_id, a.user_id, a.sport_type, a.sub_type,
       a.started_at::date AS activity_date,
       COALESCE(u.heatmap_sample_interval_m, 20) AS interval_m,
       l.geom
FROM activities a
JOIN activity_tracks t ON t.activity_id = a.id
JOIN users u ON u.id = a.user_id
CROSS JOIN LATERAL skadia_heatmap_track_lines(COALESCE(t.track_public, t.track_full)) AS l(geom)
WHERE a.id IN (SELECT activity_id FROM _track_public_heatmap_rebuild)
  AND a.has_gps
  AND NOT a.exclude_from_heatmap
  AND NOT a.is_group_secondary
  AND t.track_full IS NOT NULL;

DELETE FROM heatmap_lines
WHERE activity_id IN (SELECT activity_id FROM _track_public_heatmap_rebuild);
DELETE FROM heatmap_points
WHERE activity_id IN (SELECT activity_id FROM _track_public_heatmap_rebuild);

INSERT INTO heatmap_lines (user_id, activity_id, sport_type, sub_type, geom, geom_3857, activity_date)
SELECT user_id, activity_id, sport_type, sub_type, geom, ST_Transform(geom, 3857), activity_date
FROM _track_public_heatmap_lines;

INSERT INTO heatmap_points (user_id, activity_id, sport_type, sub_type, activity_date, geom)
SELECT user_id, activity_id, sport_type, sub_type, activity_date,
       (ST_DumpPoints(ST_Segmentize(geom::geography, interval_m)::geometry)).geom
FROM _track_public_heatmap_lines;

-- Coverage derived from the rebuilt heatmap lines is recomputed on demand.
DELETE FROM terra_incognita_cache
WHERE user_id IN (
    SELECT a.user_id::text
    FROM activities a
    WHERE a.id IN (SELECT activity_id FROM _track_public_heatmap_rebuild)
);
