-- Restores track_public as a single LineString. A masked track with several
-- outside parts cannot be represented, so only its longest part is kept (the
-- parts are never joined across a zone). A fully masked track becomes
-- LINESTRING EMPTY. Heatmap rows built from all parts are left as they are.
-- scripts/cleanup_heatmap_teleport.sql needs skadia_heatmap_track_lines and
-- does not run after this rollback.
UPDATE activity_tracks t
SET track_public = ST_Multi((
    SELECT d.geom
    FROM ST_Dump(t.track_public) AS d
    ORDER BY ST_Length(d.geom::geography) DESC, d.path[1]
    LIMIT 1
))
WHERE ST_NumGeometries(t.track_public) > 1;

ALTER TABLE activity_tracks
    ALTER COLUMN track_public TYPE geometry(LineString, 4326)
    USING CASE
        WHEN track_public IS NULL THEN NULL
        WHEN ST_IsEmpty(track_public) THEN ST_GeomFromText('LINESTRING EMPTY', 4326)
        ELSE ST_GeometryN(track_public, 1)
    END;

DROP FUNCTION IF EXISTS skadia_heatmap_track_lines(geometry, double precision);
DROP FUNCTION IF EXISTS skadia_privacy_mask_track(geometry, geometry);
DROP FUNCTION IF EXISTS skadia_privacy_zones_geom(uuid);
