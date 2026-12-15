package database

import (
	"context"
	"math"

	"github.com/jackc/pgx/v5"
)

// IsValidGeofencePolygon checks the topology of a structurally validated
// GeoJSON polygon. The caller checks coordinate ranges and size before SQL.
func IsValidGeofencePolygon(ctx context.Context, q Querier, geoJSONPolygon string) (bool, error) {
	var valid bool
	err := q.QueryRow(ctx, `
		SELECT GeometryType(g) = 'POLYGON' AND NOT ST_IsEmpty(g) AND ST_IsValid(g)
		FROM (SELECT ST_GeomFromGeoJSON($1::text) AS g) p`, geoJSONPolygon).Scan(&valid)
	return valid, err
}

// All four batch checks omit activities without usable GPS. A false result
// means GPS was available but the track or stop did not match.
func (db *DB) BatchTrackIntersectsCircle(ctx context.Context, ids []string, lat, lon, radiusM float64) (map[string]bool, error) {
	return trackCircle(ctx, db.Pool, ids, lat, lon, radiusM)
}

func (db *DB) BatchTrackIntersectsCircleTx(ctx context.Context, tx pgx.Tx, ids []string, lat, lon, radiusM float64) (map[string]bool, error) {
	return trackCircle(ctx, tx, ids, lat, lon, radiusM)
}

func (db *DB) BatchTrackIntersectsPolygon(ctx context.Context, ids []string, polygon string) (map[string]bool, error) {
	return trackPolygon(ctx, db.Pool, ids, polygon)
}

func (db *DB) BatchTrackIntersectsPolygonTx(ctx context.Context, tx pgx.Tx, ids []string, polygon string) (map[string]bool, error) {
	return trackPolygon(ctx, tx, ids, polygon)
}

func (db *DB) BatchDwellInCircle(ctx context.Context, ids []string, lat, lon, radiusM float64, minDwellSeconds int) (map[string]bool, error) {
	return dwellCircle(ctx, db.Pool, ids, lat, lon, radiusM, minDwellSeconds)
}

func (db *DB) BatchDwellInCircleTx(ctx context.Context, tx pgx.Tx, ids []string, lat, lon, radiusM float64, minDwellSeconds int) (map[string]bool, error) {
	return dwellCircle(ctx, tx, ids, lat, lon, radiusM, minDwellSeconds)
}

func (db *DB) BatchDwellInPolygon(ctx context.Context, ids []string, polygon string, minDwellSeconds int) (map[string]bool, error) {
	return dwellPolygon(ctx, db.Pool, ids, polygon, minDwellSeconds)
}

func (db *DB) BatchDwellInPolygonTx(ctx context.Context, tx pgx.Tx, ids []string, polygon string, minDwellSeconds int) (map[string]bool, error) {
	return dwellPolygon(ctx, tx, ids, polygon, minDwellSeconds)
}

// Both paths read GPS only through the visible activity row. The time
// bounds and corresponding streams are read from the same snapshot. Keep
// the unbounded path separate so valid ranges can exclude whole chunks.
const geofenceStreamSQL = `
	SELECT s.time, s.lat, s.lng, s.speed_ms, s.distance_m
	FROM activity_streams s
	WHERE c.bounded AND s.activity_id = c.id
	  AND s.time BETWEEN c.stream_time_min AND c.stream_time_max
	  AND s.lat BETWEEN -90 AND 90 AND s.lng BETWEEN -180 AND 180
	UNION ALL
	SELECT s.time, s.lat, s.lng, s.speed_ms, s.distance_m
	FROM activity_streams s
	WHERE NOT c.bounded AND s.activity_id = c.id
	  AND s.lat BETWEEN -90 AND 90 AND s.lng BETWEEN -180 AND 180`

const geofenceCandidatesSQL = `
	SELECT a.id, a.stream_time_min, a.stream_time_max,
	       (a.stream_time_rev IS NOT NULL AND a.stream_time_rev = a.streams_rev
	        AND (a.stream_time_min IS NULL) = (a.stream_time_max IS NULL)) AS bounded,
	       t.bbox, t.track_full
	FROM activities a LEFT JOIN activity_tracks t ON t.activity_id = a.id
	WHERE a.id = ANY($1::uuid[]) AND a.has_gps`

// A single valid fix does not produce an activity_tracks row. Use the
// original fixes in that case, also covering tracks yet to be built.
const trackGeometrySQL = `
	WITH tracks AS MATERIALIZED (
		SELECT c.id, COALESCE(c.track_full, (
			SELECT CASE WHEN count(*) = 1 THEN ST_SetSRID(ST_MakePoint(min(lng), min(lat)), 4326)
			            ELSE ST_MakeLine(ST_SetSRID(ST_MakePoint(lng, lat), 4326) ORDER BY time, lat, lng)
			       END
			FROM (` + geofenceStreamSQL + `) gps
		)) AS geom
		FROM (` + geofenceCandidatesSQL + `) c
	)
	SELECT id, `

func trackCircle(ctx context.Context, q dbQueryer, ids []string, lat, lon, radiusM float64) (map[string]bool, error) {
	return queryGeofence(ctx, q, ids, trackGeometrySQL+`
		ST_DWithin(geom::geography, ST_SetSRID(ST_MakePoint($2, $3), 4326)::geography, $4)
		FROM tracks WHERE geom IS NOT NULL AND NOT ST_IsEmpty(geom)`, lon, lat, radiusM)
}

func trackPolygon(ctx context.Context, q dbQueryer, ids []string, polygon string) (map[string]bool, error) {
	return queryGeofence(ctx, q, ids, trackGeometrySQL+`
		ST_Intersects(geom, ST_SetSRID(ST_GeomFromGeoJSON($2::text), 4326))
		FROM tracks WHERE geom IS NOT NULL AND NOT ST_IsEmpty(geom)`, polygon)
}

// Bound both axes using a conservative lower bound on metres per degree
// over every latitude reachable within the padded radius. Keep all
// longitudes when crossing the dateline or reaching a pole.
func circleBounds(lat, lon, radiusM float64) (west, south, east, north float64) {
	dLat := (radiusM + 50) / 110000
	south, north = max(-90, lat-dLat), min(90, lat+dLat)
	furthest := math.Abs(lat) + dLat
	if furthest < 90 {
		dLon := dLat / math.Cos(furthest*math.Pi/180)
		if math.Abs(lon)+dLon < 180 {
			return lon - dLon, south, lon + dLon, north
		}
	}
	return -180, south, 180, north
}

const circleZoneSQL = `WITH zone AS MATERIALIZED (
	SELECT ST_SetSRID(ST_MakePoint($3, $4), 4326) AS geom, $5::float8 AS radius_m,
	       ST_MakeEnvelope($6, $7, $8, $9, 4326) AS bounds
)`

const polygonZoneSQL = `WITH zone AS MATERIALIZED (
	SELECT g AS geom, NULL::float8 AS radius_m, g AS bounds
	FROM (SELECT ST_SetSRID(ST_GeomFromGeoJSON($3::text), 4326) AS g) p
)`

func dwellCircle(ctx context.Context, q dbQueryer, ids []string, lat, lon, radiusM float64, seconds int) (map[string]bool, error) {
	west, south, east, north := circleBounds(lat, lon, radiusM)
	return queryGeofence(ctx, q, ids, circleZoneSQL+dwellSQL, seconds, lon, lat, radiusM, west, south, east, north)
}

func dwellPolygon(ctx context.Context, q dbQueryer, ids []string, polygon string, seconds int) (map[string]bool, error) {
	return queryGeofence(ctx, q, ids, polygonZoneSQL+dwellSQL, seconds, polygon)
}

// Evaluate one activity at a time to bound sorting and window memory.
// Rejected boxes need just one valid fix to distinguish false from absent.
// Compressed chunks do not expose ctid, so break timestamp ties on all
// values used by the dwell calculation, consistently across storage modes.
// An excursion or fast sample breaks an island. Pauses between consecutive
// slow fixes inside the zone count in full, even across a long recording gap.
const dwellSQL = `
	, candidates AS MATERIALIZED (
		SELECT a.id, a.bounded, a.stream_time_min, a.stream_time_max,
		       a.bbox IS NULL OR ST_Intersects(a.bbox, z.bounds) AS possible
		FROM (` + geofenceCandidatesSQL + `) a CROSS JOIN zone z
	)
	SELECT c.id, result.matches
	FROM candidates c CROSS JOIN zone z
	CROSS JOIN LATERAL (
		WITH fixes AS (
			SELECT DISTINCT ON (time) time, speed_ms, distance_m,
			       ST_SetSRID(ST_MakePoint(lng, lat), 4326) AS pt
			FROM (` + geofenceStreamSQL + `
				LIMIT CASE WHEN c.possible THEN NULL ELSE 1 END
			) gps
			ORDER BY time, lat, lng, speed_ms, distance_m
		), neighbors AS (
			SELECT *, lag(pt) OVER w AS prev_pt, lead(pt) OVER w AS next_pt,
			       lag(distance_m) OVER w AS prev_m,
			       extract(epoch FROM time - lag(time) OVER w)::float8 AS dt,
			       extract(epoch FROM lead(time) OVER w - time)::float8 AS next_dt
			FROM fixes WINDOW w AS (ORDER BY time)
		), classified AS (
			SELECT time, c.possible
			       AND CASE WHEN z.radius_m IS NULL THEN ST_Covers(z.geom, pt)
			                ELSE ST_DWithin(z.geom::geography, pt::geography, z.radius_m) END
			       AND CASE WHEN speed_ms IS NOT NULL THEN speed_ms < 2
			                WHEN prev_pt IS NOT NULL THEN ST_Distance(prev_pt::geography, pt::geography) < 2 * dt
			                WHEN next_pt IS NOT NULL THEN ST_Distance(pt::geography, next_pt::geography) < 2 * next_dt
			                ELSE true END
			       AND (distance_m IS NULL OR prev_m IS NULL OR distance_m - prev_m < 2 * dt)
			       AS stationary
			FROM neighbors
		), islands AS (
			SELECT time, stationary, count(*) FILTER (WHERE NOT stationary) OVER (ORDER BY time) AS island
			FROM classified
		), spans AS (
			SELECT max(time) FILTER (WHERE stationary) - min(time) FILTER (WHERE stationary) AS duration
			FROM islands GROUP BY island
		)
		SELECT bool_or(COALESCE(extract(epoch FROM duration) >= $2::bigint, false)) AS matches FROM spans
	) result
	WHERE result.matches IS NOT NULL`

func queryGeofence(ctx context.Context, q dbQueryer, ids []string, sql string, args ...any) (map[string]bool, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, sql, append([]any{ids}, args...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make(map[string]bool, len(ids))
	for rows.Next() {
		var id string
		var match bool
		if err := rows.Scan(&id, &match); err != nil {
			return nil, err
		}
		result[id] = match
	}
	return result, rows.Err()
}
