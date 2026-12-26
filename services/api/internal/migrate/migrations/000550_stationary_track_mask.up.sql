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
    IF zones IS NULL OR ST_IsEmpty(zones) OR NOT (track && zones) THEN
        RETURN ST_Multi(track);
    END IF;
    -- A recording at one position is not a valid line. Test the position
    -- itself, including the boundary, before using line predicates.
    IF ST_Length(track) = 0 THEN
        IF ST_Intersects(ST_StartPoint(track), zones) THEN
            RETURN ST_SetSRID(ST_GeomFromText('MULTILINESTRING EMPTY'), ST_SRID(track));
        END IF;
        RETURN ST_Multi(track);
    END IF;
    IF NOT ST_Intersects(track, zones) THEN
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
