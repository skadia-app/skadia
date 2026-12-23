-- Set while a segment is private because a privacy zone took it back. Only a
-- private segment may carry it: it must never tell others about a zone.
ALTER TABLE segments
    ADD COLUMN zone_hidden_at timestamptz,
    ADD CONSTRAINT segments_zone_hidden_chk CHECK (zone_hidden_at IS NULL OR visibility = 'private');

-- The area of one zone, for all zones together and for a single changed one.
CREATE FUNCTION skadia_privacy_zone_shape(p_zone_type text, p_polygon geometry, p_center geometry, p_radius_m integer)
RETURNS geometry
LANGUAGE sql
STABLE
PARALLEL SAFE
AS $$
    SELECT ST_CollectionExtract(
        ST_MakeValid(
            CASE
                WHEN p_zone_type = 'polygon' AND p_polygon IS NOT NULL
                    THEN p_polygon
                ELSE ST_Buffer(p_center::geography, p_radius_m)::geometry
            END
        ),
        3
    )
$$;

CREATE OR REPLACE FUNCTION skadia_privacy_zones_geom(p_user_id uuid)
RETURNS geometry
LANGUAGE sql
STABLE
PARALLEL SAFE
AS $$
    SELECT ST_Union(skadia_privacy_zone_shape(z.zone_type, z.polygon, z.center, z.radius_m))
    FROM user_privacy_zones z
    WHERE z.user_id = p_user_id
      AND z.is_active = true
$$;
