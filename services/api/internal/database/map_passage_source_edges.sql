-- Keep invalid and duplicate timestamps in the input. checkpointReader
-- rejects ambiguous fixes and consumes the first row index of a valid tie.
WITH fixes AS (
    SELECT time, distance_m, lat, lng, altitude_m,
           CASE WHEN lat BETWEEN -90 AND 90 AND lng BETWEEN -180 AND 180
                THEN ST_SetSRID(ST_Point(lng, lat), 4326) END AS pt
    {{window}}
), edges AS (
    SELECT *, lag(pt) OVER w AS prev, row_number() OVER w AS ord
    FROM fixes
    WINDOW w AS (ORDER BY time, distance_m NULLS LAST)
), masks AS MATERIALIZED (
    SELECT CASE WHEN $5::boolean THEN skadia_privacy_zones_geom($4) END AS zones,
           skadia_heatmap_planar_limit(ST_SetSRID(ST_Point(0, 0), 4326), $6) AS planar
), settings AS MATERIALIZED (
    -- Compare each component separately so a remote zone cannot enlarge
    -- the box of a local one. A spherical edge may leave its planar box.
    SELECT m.*, zones::geography AS geodesic,
           ARRAY(SELECT d.geom FROM ST_Dump(zones) d) AS shapes,
           ARRAY(SELECT d.geom::geography FROM ST_Dump(zones) d) AS caps
    FROM masks m
)
SELECT time, lat, lng, altitude_m,
       CASE WHEN prev IS NULL OR pt IS NULL THEN false
            WHEN ST_Distance(prev, pt) > planar AND ST_Distance(prev::geography, pt::geography) > $6 THEN false
            WHEN zones IS NULL THEN true
            WHEN prev = pt THEN NOT (pt && ANY(shapes) AND ST_Intersects(pt, zones))
            WHEN ST_MakeLine(prev, pt) && ANY(shapes) AND ST_Intersects(ST_MakeLine(prev, pt), zones) THEN false
            WHEN ST_MakeLine(prev, pt)::geography && ANY(caps)
                THEN NOT ST_Intersects(ST_MakeLine(prev, pt)::geography, geodesic)
            ELSE true
       END
FROM edges CROSS JOIN settings
ORDER BY time, distance_m NULLS LAST, ord
