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

DROP FUNCTION IF EXISTS skadia_privacy_zone_shape(text, geometry, geometry, integer);

ALTER TABLE segments
    DROP CONSTRAINT IF EXISTS segments_zone_hidden_chk,
    DROP COLUMN IF EXISTS zone_hidden_at;
