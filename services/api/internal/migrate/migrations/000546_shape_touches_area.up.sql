-- One rule for when something on the map lies in an area: both overlap by more
-- than a square metre. A point counts as a circle with the given radius, at
-- least one metre. Merely touching the border does not count, and without an
-- area nothing does.
CREATE FUNCTION skadia_shape_touches(p_geom geometry, p_radius_m double precision, p_area geometry)
RETURNS boolean
LANGUAGE sql
IMMUTABLE
PARALLEL SAFE
AS $$
    SELECT COALESCE(CASE
        WHEN ST_Dimension(p_geom) = 0
            THEN ST_DWithin(p_geom::geography, p_area::geography, GREATEST(COALESCE(p_radius_m, 0), 1))
             AND ST_Area(ST_CollectionExtract(ST_Intersection(
                     ST_Buffer(p_geom::geography, GREATEST(COALESCE(p_radius_m, 0), 1), 64)::geometry, p_area), 3)::geography) > 1
        ELSE p_geom && p_area
            AND ST_Area(ST_CollectionExtract(ST_Intersection(p_geom, p_area), 3)::geography) > 1
    END, false)
$$;

-- Same result as before: points and circles are always stored as points.
CREATE OR REPLACE FUNCTION skadia_segment_version_touches(p_segment_version_id uuid, p_area geometry)
RETURNS boolean
LANGUAGE sql
STABLE
PARALLEL SAFE
AS $$
    SELECT EXISTS (
        SELECT 1
        FROM segment_versions sv
        WHERE sv.id = p_segment_version_id
          AND (
              (
                  sv.track && p_area
                  AND ST_Length(ST_CollectionExtract(ST_Intersection(sv.track, p_area), 2)::geography) > 1
              )
              OR EXISTS (
                  SELECT 1
                  FROM course_version_controls c
                  WHERE c.segment_version_id = sv.id
                    AND skadia_shape_touches(c.geom, COALESCE(c.hit_radius_m, c.area_radius_m), p_area)
              )
          )
    )
$$;
