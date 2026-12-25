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
                  CROSS JOIN LATERAL (SELECT GREATEST(COALESCE(c.hit_radius_m, c.area_radius_m, 0), 1) AS radius_m) r
                  WHERE c.segment_version_id = sv.id
                    AND CASE
                        WHEN c.geometry_shape IN ('point', 'circle')
                            THEN ST_DWithin(c.geom::geography, p_area::geography, r.radius_m)
                             AND ST_Area(ST_CollectionExtract(ST_Intersection(ST_Buffer(c.geom::geography, r.radius_m, 64)::geometry, p_area), 3)::geography) > 1
                        ELSE c.geom && p_area
                            AND ST_Area(ST_CollectionExtract(ST_Intersection(c.geom, p_area), 3)::geography) > 1
                    END
              )
          )
    )
$$;

DROP FUNCTION IF EXISTS skadia_shape_touches(geometry, double precision, geometry);
