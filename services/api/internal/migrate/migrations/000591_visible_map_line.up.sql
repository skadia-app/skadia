-- Keep the set estimates of the segment operations local to one recording.
-- Return the saved line number so its sport stays attached after clipping.
CREATE FUNCTION public.skadia_visible_map_lines(
    saved geometry[], current_track geometry, zones geometry, gap float8
) RETURNS TABLE(line_no bigint, geom geometry)
LANGUAGE plpgsql IMMUTABLE PARALLEL SAFE ROWS 1
SET search_path = pg_catalog, public, pg_temp
SET jit = off
AS $$
BEGIN
    IF saved IS NULL OR current_track IS NULL OR ST_IsEmpty(current_track) THEN
        RETURN;
    END IF;
    -- The usual single unedited line needs only one split.
    IF cardinality(saved) = 1 AND current_track = saved[1]
       AND (zones IS NULL OR NOT (current_track && zones)) THEN
        RETURN QUERY SELECT 1::bigint, g FROM skadia_heatmap_track_lines(current_track, gap) g;
        RETURN;
    END IF;

    RETURN QUERY
    -- Split both sides before clipping can shorten a jump into a valid edge.
    -- Match unchanged pieces by exact geometry first: this also preserves
    -- computed endpoints on masked diagonals without a geometric overlay.
    WITH current_parts AS MATERIALIZED (
        SELECT c.g, c.ord FROM skadia_heatmap_track_lines(current_track, gap) WITH ORDINALITY c(g, ord)
    ), checked AS MATERIALIZED (
        SELECT s.n, l.ord, l.g, c.g IS NOT NULL AS unchanged
        FROM unnest(saved) WITH ORDINALITY s(piece, n)
        CROSS JOIN LATERAL skadia_heatmap_track_lines(s.piece, gap) WITH ORDINALITY l(g, ord)
        LEFT JOIN (SELECT DISTINCT p.g FROM current_parts p) c ON c.g = l.g
    ), clipped AS (
        SELECT l.n, l.ord, 0 AS part, l.g FROM checked l WHERE l.unchanged
        UNION ALL
        SELECT l.n, l.ord, c.ord, ST_CollectionExtract(ST_Intersection(l.g, c.g), 2)
        FROM checked l JOIN current_parts c ON l.g && c.g WHERE NOT l.unchanged
    )
    SELECT l.n, p.geom FROM clipped l
    CROSS JOIN LATERAL ST_Dump(l.g) d
    CROSS JOIN LATERAL ST_Dump(skadia_privacy_mask_track(d.geom, zones)) p
    WHERE NOT ST_IsEmpty(p.geom)
    ORDER BY l.n, l.ord, l.part, d.path, p.path;
END;
$$;
