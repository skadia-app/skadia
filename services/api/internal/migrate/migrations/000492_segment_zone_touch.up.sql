-- Does the published shape of a segment lie in an area? Published is every
-- version that applies now or later: more than 1 m of its line, or more than
-- 1 m² of a control. Touching the border does not count, and neither do the
-- slivers that remain between two almost equal areas. A control may have a
-- radius of 5 km; 64 segments per quarter keep its outline within 0.4 m.
-- clock_timestamp() and not now(): a version may have been closed by the same
-- transaction or while this one waited for a lock.
CREATE FUNCTION skadia_segment_touches(p_segment_id uuid, p_area geometry)
RETURNS boolean
LANGUAGE sql
VOLATILE
PARALLEL SAFE
AS $$
    SELECT EXISTS (
        SELECT 1
        FROM segment_versions sv
        WHERE sv.segment_id = p_segment_id
          AND sv.validity_basis <> 'rollback_retired'
          AND (sv.valid_until_at IS NULL OR sv.valid_until_at > clock_timestamp())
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

-- From now on a row says that the shape was checked against all zones of the
-- owner. Earlier rows were about the source activity; the owner is asked again
-- the next time.
DELETE FROM segment_zone_confirmations;
