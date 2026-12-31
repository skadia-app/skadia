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
), settings AS MATERIALIZED (
    SELECT skadia_heatmap_planar_limit(ST_SetSRID(ST_Point(0, 0), 4326), $4) AS planar
)
SELECT time, lat, lng, altitude_m,
       CASE WHEN prev IS NULL OR pt IS NULL THEN false
            ELSE ST_Distance(prev, pt) <= planar OR ST_Distance(prev::geography, pt::geography) <= $4
       END
FROM edges CROSS JOIN settings
ORDER BY time, distance_m NULLS LAST, ord
