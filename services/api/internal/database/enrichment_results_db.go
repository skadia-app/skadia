package database

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
)

// GetGeoTags returns all geo tags for an activity.
func (db *DB) GetGeoTags(ctx context.Context, activityID string) ([]model.GeoTag, error) {
	return getGeoTags(ctx, db.Pool, activityID)
}

// GetOwnedGeoTags reads geo tags in the activity's account-bound transaction.
func (db *DB) GetOwnedGeoTags(ctx context.Context, userID, activityID string) ([]model.GeoTag, error) {
	return readOwnedActivityDetails(db, ctx, userID, activityID, func(ctx context.Context, tx pgx.Tx, id string) ([]model.GeoTag, error) {
		return getGeoTags(ctx, tx, id)
	})
}

func getGeoTags(ctx context.Context, q Querier, activityID string) ([]model.GeoTag, error) {
	rows, err := q.Query(ctx, `
		SELECT id, activity_id, category, name, osm_type, osm_id,
			lat, lng, ele, dist_m, duration_min, created_at,
			map_type, map_point_lat, map_point_lon,
			map_bbox_west, map_bbox_south, map_bbox_east, map_bbox_north,
			length_m, ele_m,
			ST_AsGeoJSON(map_section) AS map_section_geojson,
			source, admin_level
		FROM activity_geo_tags
		WHERE activity_id = $1
		ORDER BY COALESCE(dist_m, 0)`,
		activityID,
	)
	if err != nil {
		return nil, fmt.Errorf("get geo tags: %w", err)
	}
	defer rows.Close()

	var tags []model.GeoTag
	for rows.Next() {
		var t model.GeoTag
		if err := rows.Scan(
			&t.ID, &t.ActivityID, &t.Category, &t.Name, &t.OsmType, &t.OsmID,
			&t.Lat, &t.Lng, &t.Ele, &t.DistM, &t.DurationMin, &t.CreatedAt,
			&t.MapType, &t.MapPointLat, &t.MapPointLon,
			&t.MapBboxWest, &t.MapBboxSouth, &t.MapBboxEast, &t.MapBboxNorth,
			&t.LengthM, &t.EleM,
			&t.MapSection,
			&t.Source, &t.AdminLevel,
		); err != nil {
			return nil, fmt.Errorf("scan geo tag: %w", err)
		}
		tags = append(tags, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("get geo tags: %w", err)
	}
	if tags == nil {
		tags = []model.GeoTag{}
	}
	return tags, nil
}

// GetStreamPointNearTime returns the stream point with GPS data closest to the
// given time for the specified activity. Returns nil if no GPS points exist.
func (db *DB) GetStreamPointNearTime(ctx context.Context, activityID string, t time.Time) (*model.StreamPoint, error) {
	return getStreamPointNearTime(ctx, db.Pool, activityID, t)
}

// getStreamPointNearTime is GetStreamPointNearTime on q, bounded by the
// stored stream time range when that is valid (loadActivityStreamRows).
func getStreamPointNearTime(ctx context.Context, q Querier, activityID string, t time.Time) (*model.StreamPoint, error) {
	var sp *model.StreamPoint
	err := loadActivityStreamRows(ctx, q, activityID, `
		SELECT time, lat, lng FROM activity_streams
		WHERE activity_id = $1 AND lat IS NOT NULL`, `
		ORDER BY ABS(EXTRACT(EPOCH FROM (time - $2::timestamptz)))
		LIMIT 1`,
		[]any{t}, nil, func() { sp = nil },
		func(rows pgx.Rows) error {
			var p model.StreamPoint
			if err := rows.Scan(&p.Time, &p.Lat, &p.Lng); err != nil {
				return err
			}
			sp = &p
			return nil
		})
	if err != nil {
		return nil, fmt.Errorf("get stream point near time: %w", err)
	}
	return sp, nil
}

// GetOwnedActivityClimbs reads detected climbs in the activity's account-bound transaction.
func (db *DB) GetOwnedActivityClimbs(ctx context.Context, userID, activityID string) ([]model.Climb, error) {
	return readOwnedActivityDetails(db, ctx, userID, activityID, getActivityClimbs)
}

func getActivityClimbs(ctx context.Context, tx pgx.Tx, activityID string) ([]model.Climb, error) {
	rows, err := tx.Query(ctx,
		`SELECT id, climb_number, start_distance_m, end_distance_m, length_m,
				elevation_gain_m, avg_gradient_pct, max_gradient_pct,
				COALESCE(category, ''), sport_class
		 FROM public.activity_climbs
		 WHERE activity_id = $1
		 ORDER BY climb_number`,
		activityID)
	if err != nil {
		return nil, fmt.Errorf("get activity climbs: %w", err)
	}
	defer rows.Close()

	var climbs []model.Climb
	for rows.Next() {
		var c model.Climb
		if err := rows.Scan(&c.ID, &c.ClimbNumber, &c.StartDistanceM, &c.EndDistanceM,
			&c.LengthM, &c.ElevationGainM, &c.AvgGradientPct, &c.MaxGradientPct,
			&c.Category, &c.SportClass); err != nil {
			return nil, fmt.Errorf("scan activity climb: %w", err)
		}
		climbs = append(climbs, c)
	}
	if climbs == nil {
		climbs = []model.Climb{}
	}
	return climbs, rows.Err()
}

// GetOwnedActivityStops reads detected stops in the activity's account-bound transaction.
func (db *DB) GetOwnedActivityStops(ctx context.Context, userID, activityID string) ([]model.ActivityStop, error) {
	return readOwnedActivityDetails(db, ctx, userID, activityID, getActivityStops)
}

func getActivityStops(ctx context.Context, tx pgx.Tx, activityID string) ([]model.ActivityStop, error) {
	rows, err := tx.Query(ctx,
		`SELECT id, started_at, ended_at, duration_s,
		        ST_Y(location::geometry) AS lat, ST_X(location::geometry) AS lng,
		        name, poi_type, poi_name, poi_osm_id, poi_category, confidence
		 FROM public.activity_stops WHERE activity_id = $1 ORDER BY started_at`,
		activityID)
	if err != nil {
		return nil, fmt.Errorf("get activity stops: %w", err)
	}
	defer rows.Close()
	var stops []model.ActivityStop
	for rows.Next() {
		var s model.ActivityStop
		if err := rows.Scan(&s.ID, &s.StartedAt, &s.EndedAt, &s.DurationS,
			&s.Lat, &s.Lng, &s.Name, &s.PoiType, &s.PoiName, &s.PoiOsmID, &s.PoiCategory, &s.Confidence); err != nil {
			return nil, fmt.Errorf("scan activity stop: %w", err)
		}
		stops = append(stops, s)
	}
	return stops, rows.Err()
}

// DeleteActivityGeoTags removes all geo tags for an activity (Stage 2 data).
func (db *DB) DeleteActivityGeoTags(ctx context.Context, activityID string) error {
	_, err := db.Pool.Exec(ctx, `DELETE FROM activity_geo_tags WHERE activity_id = $1`, activityID)
	return err
}

// DeleteActivityStops removes all stops for an activity (Stage 2 data).
func (db *DB) DeleteActivityStops(ctx context.Context, activityID string) error {
	_, err := db.Pool.Exec(ctx, `DELETE FROM activity_stops WHERE activity_id = $1`, activityID)
	return err
}

// ClearTrackResults removes the results derived from the track or the shown
// points of an activity of the user, whether or not their detection is enabled:
// climbs, stops, intervals, detected laps, place tags and surfaces. Lifts and
// segment efforts have their own ways out.
func (db *DB) ClearTrackResults(ctx context.Context, userID, activityID string) error {
	return pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		var one int
		if err := tx.QueryRow(ctx, `SELECT 1 FROM activities WHERE id = $1 AND user_id = $2 FOR NO KEY UPDATE`, activityID, userID).Scan(&one); err != nil {
			return fmt.Errorf("clear track results: %w", err)
		}
		for _, table := range []string{
			"activity_climbs", "activity_stops", "activity_intervals", "activity_detected_laps",
			"activity_geo_tags", "activity_enrichments", "activity_enrichment_meta",
		} {
			if _, err := tx.Exec(ctx, `DELETE FROM `+table+` WHERE activity_id = $1`, activityID); err != nil {
				return fmt.Errorf("clear %s: %w", table, err)
			}
		}
		return nil
	})
}

// VisitedPOI represents a unique visited restaurant/hut.
type VisitedPOI struct {
	Name    string  `json:"name"`
	Lat     float64 `json:"lat"`
	Lng     float64 `json:"lng"`
	Count   int     `json:"count"`
	PoiType string  `json:"poi_type,omitempty"`
}

// FoodStopSQL is the condition that a stop, aliased as s, was at a place that
// serves food or drinks. It reads the type, which older stops have as well.
const FoodStopSQL = `s.poi_type IN ('restaurant', 'cafe', 'pub', 'biergarten', 'fast_food', 'ice_cream', 'bar', 'food_court', 'alpine_hut')`

// GetVisitedPOIs returns the food stops (FoodStopSQL) of at least 15 minutes, on
// activities that count for the places (contributesToPlacesSQL).
func (db *DB) GetVisitedPOIs(ctx context.Context, userID string) ([]VisitedPOI, error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT
			s.poi_name,
			COALESCE(MIN(s.poi_type), ''),
			AVG(ST_Y(s.location::geometry)) AS lat,
			AVG(ST_X(s.location::geometry)) AS lng,
			COUNT(*) AS count
		FROM activity_stops s
		JOIN activities a ON a.id = s.activity_id
		WHERE a.user_id = $1
		  AND `+contributesToPlacesSQL("$1")+`
		  AND s.poi_name IS NOT NULL
		  AND `+FoodStopSQL+`
		  AND s.duration_s >= 900
		GROUP BY s.poi_osm_id, s.poi_name
		ORDER BY count DESC, s.poi_name
	`, userID)
	if err != nil {
		return nil, fmt.Errorf("get visited pois: %w", err)
	}
	defer rows.Close()
	var result []VisitedPOI
	for rows.Next() {
		var p VisitedPOI
		if err := rows.Scan(&p.Name, &p.PoiType, &p.Lat, &p.Lng, &p.Count); err != nil {
			return nil, err
		}
		result = append(result, p)
	}
	return result, rows.Err()
}
