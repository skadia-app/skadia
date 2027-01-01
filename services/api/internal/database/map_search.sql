-- $1 account, $2 tile parameters, $3/$4 geographic envelopes,
-- $5 projected polygon or geographic point, $6 radius, $7 last world,
-- $8 optional selected outing, $9 transition sport, $10 projected world
-- width and $11 sphere radius. Return entire permitted lines for a hit.
WITH candidates AS MATERIALIZED (
    SELECT DISTINCT h.activity_id
    FROM public.heatmap_lines h
    WHERE h.user_id = $1 {{selection}} AND (
        h.geom && ST_MakeEnvelope(($3::float8[])[1], $3[2], $3[3], $3[4], 4326)
        OR h.geom && ST_MakeEnvelope(($4::float8[])[1], $4[2], $4[3], $4[4], 4326)
    )
),
{{allowed}}, area AS MATERIALIZED (
    SELECT ST_GeomFromEWKB($5) AS shape
), intersections AS (
    SELECT a.id, a.parent_id, a.outing_id, a.is_electric, a.geom, a.sport_type, a.sub_type
    FROM allowed a CROSS JOIN area f
    WHERE CASE WHEN $6::float8 IS NOT NULL
        THEN ST_DistanceSphere(a.geom, f.shape, $11::float8) <= $6 + 1e-8
        ELSE EXISTS (
            SELECT FROM generate_series(-1, $7::integer) world
            -- Allow for roundoff between the two Mercator implementations.
            WHERE ST_DWithin(ST_Transform(a.geom, 3857),
                             ST_Translate(f.shape, -world * $10::float8, 0), 1e-7)
        ) END
), hits AS (
    SELECT i.*,
           bool_or(parent_id IS NULL) OVER recording AS has_whole,
           bool_or(parent_id IS NOT NULL) OVER recording AS has_parts
    FROM intersections i
    WINDOW recording AS (PARTITION BY COALESCE(parent_id,id))
), matched AS (
    SELECT *, (parent_id IS NULL OR NOT has_whole) AS draw FROM hits
)
