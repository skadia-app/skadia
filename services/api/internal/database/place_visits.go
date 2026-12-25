package database

// Every recording of an outing may have found places the others lack. The common
// table expressions here have the places of all recordings that contribute to
// them, with the outing each belongs to: a place counts once per outing, and its
// date is that of the outing.
//
// They look up the places per recording, with OFFSET 0, see contributionsSQL.

// PlaceVisitsSQL returns the common table expressions, without WITH, that end
// with place_visits (PlacesOfSQL) for all recordings of the user. user is the
// parameter of the query with the id of the user.
func PlaceVisitsSQL(user, condition string) string {
	return PlaceRecordingsSQL(user) + `, ` + PlacesOfSQL("place_recordings", condition)
}

// FoodVisitsSQL is PlaceVisitsSQL for food_visits (FoodStopsOfSQL).
func FoodVisitsSQL(user string) string {
	return PlaceRecordingsSQL(user) + `, ` + FoodStopsOfSQL("place_recordings")
}

// PlaceRecordingsSQL returns the common table expressions, without WITH, that end
// with place_recordings: activity_id and outing_id of the recordings whose places
// count. user is the parameter of the query with the id of the user.
func PlaceRecordingsSQL(user string) string {
	return contributionsSQL(CountingPlaces, user) + `, place_recordings AS (
        SELECT activity_id, outing_id FROM contributions WHERE contributes
    )`
}

// PlacesOfSQL returns the common table expression place_visits, without WITH: the
// place tags that meet the condition on their row g, with id, category, name,
// osm_type, osm_id, admin_level, ele, ele_m, lat, lng and created_at. recordings
// names a table with one row per recording, whose columns are included. One of
// them is activity_id.
//
// Older tags lack the OSM type. It is that of the other tags with the same id and
// category if these agree on one, and stays null otherwise. The condition must not
// tell tags apart that have both in common. The id goes first in the window, as it
// sorts faster than the text.
func PlacesOfSQL(recordings, condition string) string {
	return `place_visits AS (
        SELECT r.*, g.id, g.category, g.name,
               COALESCE(g.osm_type, CASE WHEN g.osm_id IS NOT NULL AND min(g.osm_type) OVER same = max(g.osm_type) OVER same
                                         THEN min(g.osm_type) OVER same END) AS osm_type,
               g.osm_id, g.admin_level, g.ele, g.ele_m, g.lat, g.lng, g.created_at
        FROM ` + recordings + ` r
        CROSS JOIN LATERAL (
            SELECT g.* FROM activity_geo_tags g WHERE g.activity_id = r.activity_id AND (` + condition + `) OFFSET 0
        ) g
        WINDOW same AS (PARTITION BY g.osm_id, g.category)
    )`
}

// FoodStopsOfSQL returns the common table expression food_visits, without WITH:
// the food stops (FoodStopSQL), with id, started_at, duration_s, location,
// poi_name, poi_type and poi_osm_id. recordings is that of PlacesOfSQL.
func FoodStopsOfSQL(recordings string) string {
	return `food_visits AS (
        SELECT r.*, s.id, s.started_at, s.duration_s, s.location, s.poi_name, s.poi_type, s.poi_osm_id
        FROM ` + recordings + ` r
        CROSS JOIN LATERAL (
            SELECT s.* FROM activity_stops s WHERE s.activity_id = r.activity_id AND ` + FoodStopSQL + ` OFFSET 0
        ) s
    )`
}
