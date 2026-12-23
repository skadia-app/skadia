-- Warning: the previous version does not know the rule. After this step,
-- leaderboards and counts show efforts inside privacy zones again.
DROP TRIGGER IF EXISTS trg_segment_efforts_privacy_zone ON segment_efforts;
DROP FUNCTION IF EXISTS segment_efforts_set_privacy_zone();
DROP FUNCTION IF EXISTS skadia_effort_in_privacy_zone(uuid, uuid, uuid, timestamptz, integer);
DROP FUNCTION IF EXISTS skadia_lock_privacy_zones(uuid, boolean);

CREATE OR REPLACE FUNCTION skadia_segment_touches(p_segment_id uuid, p_area geometry)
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

DROP FUNCTION IF EXISTS skadia_segment_version_touches(uuid, geometry);

ALTER TABLE segment_efforts DROP COLUMN IF EXISTS in_privacy_zone;
