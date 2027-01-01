package database

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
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

// GetStreamPointNearTime returns the shown stream point with GPS data closest to the
// given time for the specified activity. Returns nil if no GPS points exist.
func (db *DB) GetStreamPointNearTime(ctx context.Context, activityID string, t time.Time) (*model.StreamPoint, error) {
	return getStreamPointNearTime(ctx, db.Pool, activityID, t)
}

// getStreamPointNearTime is GetStreamPointNearTime on q, bounded by the
// stored stream time range when that is valid (loadActivityStreamRows).
func getStreamPointNearTime(ctx context.Context, q Querier, activityID string, t time.Time) (*model.StreamPoint, error) {
	var sp *model.StreamPoint
	err := loadActivityStreamRows(ctx, q, activityID, `
		SELECT time, lat, lng FROM activity_streams s
		WHERE activity_id = $1 AND lat IS NOT NULL
		  AND EXISTS (SELECT 1 FROM activities a WHERE a.id = s.activity_id AND `+ShownPointSQL("a", "s.time")+`)`, `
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
// climbs, stops, intervals, detected laps, place tags and surfaces, and the
// lifts outside the shown part (clearHiddenLiftsTx). Other segment efforts have
// their own way out.
func (db *DB) ClearTrackResults(ctx context.Context, userID, activityID string) error {
	return pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		if err := lockForResultsTx(ctx, tx, userID, activityID); err != nil {
			return err
		}
		if err := clearHiddenLiftsTx(ctx, tx, userID, activityID); err != nil {
			return err
		}
		tables := slices.Concat(slices.Collect(maps.Values(positionResultTables))...)
		return deleteResultsTx(ctx, tx, activityID, append(tables, pointResultTables...))
	})
}

// positionResultTables hold the results a detection derives from the positions
// of an activity, by the rule source they feed, pointResultTables those that need
// only its other points. Lifts and segment efforts have their own way out.
var (
	positionResultTables = map[string][]string{
		"stops":    {"activity_stops"},
		"laps":     {"activity_detected_laps"},
		"summits":  {"activity_geo_tags"},
		"borders":  {"activity_geo_tags"},
		"surfaces": {"activity_enrichments", "activity_enrichment_meta"},
	}
	pointResultTables = []string{"activity_climbs", "activity_intervals"}
)

// mapResultSources are the rule sources whose results come from comparing the
// track with map data.
var mapResultSources = []string{"borders", "stops", "summits", "surfaces"}

// DiscardOutdatedMapResults removes the results found on the map from an
// activity of the user while a rebuild of its track is pending, and marks their
// rule sources as unavailable: they belong to the course before the change, so
// neither a title nor a rule may use them. Without a pending rebuild it changes
// nothing. The caller holds the activity's post-process lock, under which a
// rebuild ends too (FinishTrackRebuild).
func (db *DB) DiscardOutdatedMapResults(ctx context.Context, userID, activityID string) error {
	return pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		var pending bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM activity_derived_recompute_queue
			WHERE activity_id = $1 AND user_id = $2 AND rebuild_track_at IS NOT NULL)`, activityID, userID).Scan(&pending); err != nil {
			return fmt.Errorf("discard outdated map results: %w", err)
		}
		if !pending {
			return nil
		}
		if err := lockForResultsTx(ctx, tx, userID, activityID); err != nil {
			return err
		}
		var tables []string
		for _, source := range mapResultSources {
			tables = append(tables, positionResultTables[source]...)
		}
		if err := deleteResultsTx(ctx, tx, activityID, tables); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE activities SET rule_unavailable_sources = ARRAY(
			SELECT DISTINCT k FROM unnest(rule_unavailable_sources || $3::text[]) k ORDER BY k)
			WHERE id = $1 AND user_id = $2`, activityID, userID, mapResultSources); err != nil {
			return fmt.Errorf("discard outdated map results: %w", err)
		}
		return nil
	})
}

// ClearPositionResults removes the results that feed the given rule sources
// (positionResultTables) from an activity of the user without GPS. It reports
// false and removes nothing if the activity is gone or has GPS by now: a
// recording that replaced the earlier one keeps its results.
func (db *DB) ClearPositionResults(ctx context.Context, userID, activityID string, sources ...string) (cleared bool, err error) {
	var tables []string
	for _, source := range sources {
		found, ok := positionResultTables[source]
		if !ok {
			return false, fmt.Errorf("clear results of activity: %q has no result table", source)
		}
		tables = append(tables, found...)
	}
	err = pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		var hasGPS bool
		err := tx.QueryRow(ctx, `SELECT has_gps FROM activities WHERE id = $1 AND user_id = $2 FOR NO KEY UPDATE`, activityID, userID).Scan(&hasGPS)
		if errors.Is(err, pgx.ErrNoRows) || err == nil && hasGPS {
			return nil
		}
		if err != nil {
			return fmt.Errorf("clear results of activity: %w", err)
		}
		cleared = true
		return deleteResultsTx(ctx, tx, activityID, tables)
	})
	return cleared && err == nil, err
}

// ClearPointResults removes the climbs and intervals of an activity of the user.
func (db *DB) ClearPointResults(ctx context.Context, userID, activityID string) error {
	return pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		if err := lockForResultsTx(ctx, tx, userID, activityID); err != nil {
			return err
		}
		return deleteResultsTx(ctx, tx, activityID, pointResultTables)
	})
}

func lockForResultsTx(ctx context.Context, tx pgx.Tx, userID, activityID string) error {
	var one int
	if err := tx.QueryRow(ctx, `SELECT 1 FROM activities WHERE id = $1 AND user_id = $2 FOR NO KEY UPDATE`, activityID, userID).Scan(&one); err != nil {
		return fmt.Errorf("clear results of activity: %w", err)
	}
	return nil
}

func deleteResultsTx(ctx context.Context, tx pgx.Tx, activityID string, tables []string) error {
	tables = slices.Clone(tables)
	slices.Sort(tables)
	for _, table := range slices.Compact(tables) {
		if _, err := tx.Exec(ctx, `DELETE FROM `+table+` WHERE activity_id = $1`, activityID); err != nil {
			return fmt.Errorf("clear %s: %w", table, err)
		}
	}
	return nil
}

// clearHiddenLiftsTx removes the lifts outside the shown part of an activity, or
// all without a track, with their efforts. The others stay, because the user may
// have confirmed them; only their detection replaces them. Rejected lifts stay
// as a record of that decision. One effort can span several lifts, so a lift
// that stays can lose it. The caller holds the activity.
func clearHiddenLiftsTx(ctx context.Context, tx pgx.Tx, userID, activityID string) error {
	if _, err := LockImportedLiftEffortsTx(ctx, tx, activityID, userID); err != nil {
		return err
	}
	window, _, err := ActivityEditWindow(ctx, tx, activityID, userID)
	if err != nil {
		return err
	}
	for _, sql := range []string{
		`DELETE FROM activity_lift_candidates l USING activities a
		 WHERE l.activity_id = $1 AND a.id = l.activity_id AND a.user_id = $2 AND NOT l.rejected_by_user
		   AND (NOT a.has_gps OR l.started_at < $3::timestamptz OR l.ended_at > $4::timestamptz)`,
		`DELETE FROM segment_efforts l USING activities a, segments s
		 WHERE l.activity_id = $1 AND a.id = l.activity_id AND a.user_id = $2 AND s.id = l.segment_id AND ` + ImportedLiftSQL("s") + `
		   AND (NOT a.has_gps OR l.started_at < $3::timestamptz OR l.started_at + make_interval(secs => l.elapsed_time_s) > $4::timestamptz)`,
	} {
		if _, err := tx.Exec(ctx, sql, activityID, userID, window.From, window.To); err != nil {
			return fmt.Errorf("clear lifts outside the shown part: %w", err)
		}
	}
	if _, err := tx.Exec(ctx, `
		UPDATE activity_lift_candidates l SET segment_effort_id = NULL FROM activities a
		WHERE l.activity_id = $1 AND a.id = l.activity_id AND a.user_id = $2 AND l.segment_effort_id IS NOT NULL
		  AND NOT EXISTS (SELECT 1 FROM segment_efforts e WHERE e.id = l.segment_effort_id AND e.activity_id = l.activity_id)`,
		activityID, userID); err != nil {
		return fmt.Errorf("detach lifts from removed efforts: %w", err)
	}
	return nil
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

// GetVisitedPOIs returns the places with a food stop of at least 15 minutes
// (FoodVisitsSQL). An outing is one visit, however many devices recorded the stop
// and however often the user came back. The name is that of the last stop. Stops do
// not have the OSM type, so a node and a way with the same id would be one place.
func (db *DB) GetVisitedPOIs(ctx context.Context, userID string) ([]VisitedPOI, error) {
	rows, err := db.Pool.Query(ctx, `
		WITH `+FoodVisitsSQL("$1")+`
		SELECT
			(array_agg(s.poi_name ORDER BY s.started_at DESC, s.id))[1] AS name,
			COALESCE(MIN(s.poi_type), ''),
			AVG(ST_Y(s.location::geometry)) AS lat,
			AVG(ST_X(s.location::geometry)) AS lng,
			COUNT(DISTINCT s.outing_id) AS count
		FROM food_visits s
		WHERE s.poi_name IS NOT NULL
		  AND s.duration_s >= 900
		GROUP BY s.poi_osm_id, CASE WHEN s.poi_osm_id IS NULL THEN s.poi_name END
		ORDER BY count DESC, name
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
