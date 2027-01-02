package tools

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/calendar"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbrole"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestRegisterGeoToolsOwnershipSplit(t *testing.T) {
	reg := NewRegistry()
	RegisterGeoTools(reg)

	tests := map[string]bool{
		"query_geo_features":          true,
		"query_activity_geo_context":  true,
		"search_pois_nearby":          false,
		"search_trails_by_difficulty": false,
	}
	for name, wantUserOwned := range tests {
		tool := reg.tools[name]
		if tool == nil {
			t.Fatalf("tool %q was not registered", name)
		}
		if tool.Permission != PermissionRead {
			t.Fatalf("%s permission = %q, want read", name, tool.Permission)
		}
		if tool.IsUserOwned != wantUserOwned {
			t.Fatalf("%s IsUserOwned = %v, want %v", name, tool.IsUserOwned, wantUserOwned)
		}
		if err := validateSchema(name, tool.InputSchema); err != nil {
			t.Fatalf("%s schema invalid: %v", name, err)
		}
	}
}

// geoFeatures runs the tool as the user.
func geoFeatures(t *testing.T, deps *Deps, userID string, args queryGeoFeaturesArgs) map[string]any {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	result, err := executeQueryGeoFeatures(t.Context(), deps, userID, raw)
	if err != nil {
		t.Fatalf("%s: %v", raw, err)
	}
	return result.(map[string]any)
}

// A place counts once per outing, whichever of its recordings has it. The outing
// gives the date, the title and the link, the recording with the place its sport
// and the other values.
func TestGeoFeaturesCountOutings(t *testing.T) {
	pool := testdb.Open(t)
	deps := readerDeps(t, &database.DB{Pool: pool})
	seed := testdb.SeedRecordingGroups(t, pool)
	id := seed.Activities
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(t.Context(), sql, args...); err != nil {
			t.Fatalf("%v\n%s", err, sql)
		}
	}
	exec(`UPDATE activities SET title = 'Whole day', started_at = '2025-12-31 22:00Z' WHERE id = $1`, id["triathlon"])
	exec(`UPDATE activities SET started_at = '2026-01-01 01:00Z', visited_country_codes = '{CH}' WHERE id = $1`, id["triathlon bike"])
	exec(`UPDATE activity_geo_tags SET ele_m = CASE WHEN activity_id = $1 THEN 1500 ELSE 1600 END WHERE activity_id IN ($1, $2)`, id["triathlon bike"], id["triathlon second"])
	stop := func(activity string, name, osmID any, minutes, seconds int) {
		t.Helper()
		exec(`INSERT INTO activity_stops (activity_id, poi_name, poi_type, poi_osm_id, duration_s, location, started_at, ended_at)
			SELECT id, $2, 'cafe', $3, $5, ST_SetSRID(ST_MakePoint(-140.5, -45.5), 4326), started_at + $4 * interval '1 minute', started_at + $4 * interval '1 minute'
			FROM activities WHERE id = $1`, id[activity], name, osmID, minutes, seconds)
	}
	stop("pair", "Cafe One", 71, 30, 600)
	stop("pair", "Cafe One", 71, 90, 900) // on the way back
	stop("pair second", "Cafe 1", 71, 30, 700)
	stop("repeat", "Cafe One", 71, 30, 600)
	stop("pair", "Kiosk", nil, 40, 300)
	stop("pair second", "Kiosk", nil, 40, 310)
	stop("pair second", nil, nil, 50, 200)
	stop("pair second", nil, nil, 60, 200)

	// The second device started first, but the places of the primary go first.
	exec(`UPDATE activities AS second SET started_at = pair.started_at - interval '1 minute' FROM activities pair WHERE second.id = $1 AND pair.id = $2`, id["pair second"], id["pair"])
	days := 36500
	for _, tt := range []struct {
		name string
		args queryGeoFeaturesArgs
		want int64
	}{
		{"summits", queryGeoFeaturesArgs{FeatureType: "summit"}, 4},
		{"everything", queryGeoFeaturesArgs{}, 4},
		{"summits of a sport", queryGeoFeaturesArgs{FeatureType: "summit", SportType: "cycling"}, 4},
		{"summits of a sport without them", queryGeoFeaturesArgs{FeatureType: "summit", SportType: "running"}, 0},
		{"summits in a country of the leg", queryGeoFeaturesArgs{FeatureType: "summit", CountryCodes: []string{"CH"}}, 1},
		{"high summits", queryGeoFeaturesArgs{FeatureType: "summit", MinElevation: new(1550.0)}, 4},
		{"summits of the year the outing began", queryGeoFeaturesArgs{FeatureType: "summit", DateFrom: "2025-01-01", DateTo: "2025-12-31"}, 1},
		{"summits of the year after", queryGeoFeaturesArgs{FeatureType: "summit", DateFrom: "2026-01-01", DateTo: "2026-12-31"}, 3},
		{"food stops", queryGeoFeaturesArgs{FeatureType: "gastronomy"}, 5},
		// Named activities are shown with their own places, also those left out.
		{"named primary", queryGeoFeaturesArgs{FeatureType: "summit", ActivityIDs: []string{id["pair"]}}, 1},
		{"named second device", queryGeoFeaturesArgs{FeatureType: "summit", ActivityIDs: []string{id["pair second"], id["excluded second"]}}, 3},
		{"named food stops", queryGeoFeaturesArgs{FeatureType: "gastronomy", ActivityIDs: []string{id["pair"]}}, 3},
		{"activity of another account", queryGeoFeaturesArgs{ActivityIDs: []string{id["pair"]}}, 0},
	} {
		user := seed.UserID
		if tt.name == "activity of another account" {
			user = seed.OtherID
		}
		if tt.args.DateFrom == "" {
			tt.args.Days = &days
		}
		for _, groupBy := range []string{"none", "year", "sport", "feature"} {
			tt.args.GroupBy = groupBy
			got := geoFeatures(t, deps, user, tt.args)
			if features := got["features"].([]map[string]any); got["total_count"] != tt.want || int64(len(features)) != tt.want {
				t.Errorf("%s: %v places, %d listed, want %d", tt.name, got["total_count"], len(features), tt.want)
			}
			grouped, _ := got["grouped"].([]map[string]any)
			sum := int64(0)
			for _, group := range grouped {
				sum += group["count"].(int64)
			}
			if groupBy != "none" && sum != tt.want {
				t.Errorf("%s by %s: %d places in groups, want %d: %v", tt.name, groupBy, sum, tt.want, grouped)
			}
		}
	}

	leg := geoFeatures(t, deps, seed.UserID, queryGeoFeaturesArgs{FeatureType: "summit", DateFrom: "2025-01-01", DateTo: "2025-12-31"})["features"].([]map[string]any)[0]
	if leg["activity_id"] != id["triathlon"] || leg["activity_title"] != "Whole day" || leg["sport_type"] != "cycling" || leg["ele"] != 1500.0 || dateString(leg["activity_date"])[:10] != "2025-12-31" {
		t.Errorf("summit of a leg = %v, want the outing with the sport and the elevation of its leg", leg)
	}
	if leg["recorded_in_activity_id"] != id["triathlon bike"] {
		t.Errorf("summit of a leg = %v, want the id of the leg as well", leg)
	}
	cafes := geoFeatures(t, deps, seed.UserID, queryGeoFeaturesArgs{FeatureType: "gastronomy", Days: &days, OrderBy: "date"})["features"].([]map[string]any)
	for _, cafe := range cafes {
		if cafe["activity_id"] != id["pair"] && cafe["activity_id"] != id["repeat"] {
			t.Errorf("food stop = %v, want the activity itself", cafe)
		}
		if cafe["activity_id"] == id["pair"] && cafe["name"] == "Cafe One" && cafe["duration_s"] != int32(600) {
			t.Errorf("food stop = %v, want the first one of the primary", cafe)
		}
		if cafe["name"] == "Cafe One" && cafe["recorded_in_activity_id"] != nil {
			t.Errorf("food stop = %v, want no other recording", cafe)
		}
		if cafe["name"] == "Cafe 1" {
			t.Error("the stop of the second device goes before that of the primary")
		}
	}
}

// A place is an OSM object, or else a name within its category and administrative
// level. A river is its name, since it consists of many ways. The number of places and the groups have to agree on that.
func TestGeoFeaturesTellPlacesApart(t *testing.T) {
	pool := testdb.Open(t)
	deps := readerDeps(t, &database.DB{Pool: pool})
	userID := insertActivityToolUser(t, pool)
	first, second := insertActivityToolActivity(t, pool, userID, "First"), insertActivityToolActivity(t, pool, userID, "Second")
	if _, err := pool.Exec(t.Context(), `INSERT INTO activity_geo_tags (activity_id, category, name, osm_type, osm_id, admin_level) VALUES
		($1, 'summit', 'Old Name', 'N', 9000000021, NULL), ($2, 'summit', 'New Name', 'N', 9000000021, NULL),
		($1, 'summit', 'Old Name', 'W', 9000000021, NULL),
		($1, 'summit', 'Old Name', 'N', 9000000022, NULL),
		($1, 'flowing_water', 'River', 'W', 9000000031, NULL), ($1, 'flowing_water', 'River', 'W', 9000000032, NULL), ($2, 'flowing_water', 'River', 'W', 9000000033, NULL),
		($1, 'border', 'Same Name', NULL, NULL, 2), ($1, 'border', 'Same Name', NULL, NULL, 4), ($2, 'border', 'Same Name', NULL, NULL, 4)`, first, second); err != nil {
		t.Fatal(err)
	}
	days := 36500
	for _, tt := range []struct {
		feature string
		want    int64
		groups  []int64
	}{
		{"summit", 4, []int64{1, 1, 2}},
		{"border", 3, []int64{1, 2}},
		{"river", 2, []int64{2}},
		{"", 9, []int64{1, 1, 1, 2, 2, 2}},
	} {
		got := geoFeatures(t, deps, userID, queryGeoFeaturesArgs{FeatureType: tt.feature, Days: &days, GroupBy: "feature"})
		var counts []int64
		for _, group := range got["grouped"].([]map[string]any) {
			counts = append(counts, group["count"].(int64))
		}
		slices.Sort(counts)
		if got["total_count"] != tt.want || !slices.Equal(counts, tt.groups) {
			t.Errorf("%q: %v places in groups %v, want %d in %v", tt.feature, got["total_count"], counts, tt.want, tt.groups)
		}
	}
}

func TestGeoVisitsSelection(t *testing.T) {
	for _, tc := range []struct {
		args queryGeoFeaturesArgs
		want []any
	}{
		{queryGeoFeaturesArgs{DateFrom: " 2025-01-01 ", DateTo: " 2025-01-02 "}, []any{"user", "2025-01-01", "2025-01-02"}},
		{queryGeoFeaturesArgs{DateFrom: "2025-01-01"}, []any{"user", "2025-01-01"}},
		{queryGeoFeaturesArgs{Days: new(10), DateTo: "2026-05-05"}, []any{"user", "2026-05-03", "2026-05-05"}},
		{queryGeoFeaturesArgs{}, []any{"user", "2025-05-13", "2026-05-12"}},
		{queryGeoFeaturesArgs{SportQuery: "e-bike"}, []any{"user", "2025-05-13", "2026-05-12", "cycling", true}},
	} {
		window, err := fixturePlaces("user", tc.args, fixedAgentToolNow())
		if err != nil || !slices.Equal(window.params, tc.want) {
			t.Errorf("%+v: window %v, error %v, want %v", tc.args, window.params, err, tc.want)
		}
	}
	subType := "trail"
	query, err := fixturePlaces("user", queryGeoFeaturesArgs{FeatureType: "lake", SubType: &subType, Limit: new(500)}, fixedAgentToolNow())
	if err != nil {
		t.Fatal(err)
	}
	if query.featureType != "still_water" || !slices.Contains(query.params, any("still_water")) || !slices.Contains(query.params, any("trail")) {
		t.Errorf("type %q, params %v", query.featureType, query.params)
	}
	if got := geoLimit(queryGeoFeaturesArgs{Limit: new(500)}); got != 100 {
		t.Errorf("limit = %d, want 100", got)
	}
	for _, args := range []queryGeoFeaturesArgs{{ActivityIDs: []string{"no id"}}, {DateTo: "tomorrow"}, {DateFrom: "yesterday"}} {
		if _, err := fixturePlaces("user", args, fixedAgentToolNow()); err == nil {
			t.Errorf("%+v: no error", args)
		}
	}
}

// After a large import the activities are analyzed first (migration 000509), so
// for a while the planner knows nothing about their places. The queries must not
// read all of them for each activity then.
func TestGeoFeaturesWithoutStatistics(t *testing.T) {
	const activities = 3000
	pool := testdb.Open(t)
	userID := insertActivityToolUser(t, pool)
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context()) //nolint:errcheck
	for _, sql := range []string{
		`SET LOCAL session_replication_role = replica`, // the triggers take long for so many rows
		`INSERT INTO activities (user_id, sport_type, started_at) SELECT $1, 'cycling', '2020-01-01Z'::timestamptz + n * interval '1 hour' FROM generate_series(1, ` + strconv.Itoa(activities) + `) n`,
		`INSERT INTO activity_geo_tags (activity_id, category, name, osm_type, osm_id, ele_m) SELECT id, 'summit', 'Peak', 'N', 9000000009, 2100 FROM activities WHERE user_id = $1`,
		`INSERT INTO activity_stops (activity_id, poi_name, poi_type, duration_s, started_at, ended_at) SELECT id, 'Hut', 'alpine_hut', 1800, started_at, started_at FROM activities WHERE user_id = $1`,
		`SET LOCAL session_replication_role = origin`,
		`ANALYZE activities`,
		`SET LOCAL statement_timeout = '10s'`,
		`SELECT set_config('app.current_user_id', $1, true)`,
		`SET LOCAL ROLE ` + pgx.Identifier{dbrole.ForDatabase(dbrole.Readonly, tx.Conn().Config().Database)}.Sanitize(),
	} {
		var args []any
		if strings.Contains(sql, "$1") {
			args = append(args, userID)
		}
		if _, err := tx.Exec(t.Context(), sql, args...); err != nil {
			t.Fatalf("%v\n%s", err, sql)
		}
	}
	for _, args := range []queryGeoFeaturesArgs{
		{DateFrom: "2020-01-01", GroupBy: "feature"},
		{FeatureType: "summit", SportType: "cycling", GroupBy: "year", MinElevation: new(1000.0), DateFrom: "2020-01-01"},
		{FeatureType: "gastronomy", SportType: "cycling", GroupBy: "year", DateFrom: "2020-01-01"},
	} {
		query, err := fixturePlaces(userID, args, fixedAgentToolNow())
		if err != nil {
			t.Fatal(err)
		}
		for name, sql := range map[string]string{
			"count":  query.countSQL(),
			"list":   `SELECT count(*) FROM (` + query.listSQL(args) + `) l`,
			"groups": `SELECT sum(count)::bigint FROM (` + query.groupsSQL(args) + `) g`,
		} {
			want := int64(activities)
			if name == "list" {
				want = 20
			}
			fastest := time.Duration(0)
			for range 3 {
				start := time.Now()
				var n int64
				if err := tx.QueryRow(t.Context(), sql, query.params...).Scan(&n); err != nil {
					t.Fatalf("%s, %s: %v after %v", args.FeatureType, name, err, time.Since(start))
				}
				if n != want {
					t.Fatalf("%s, %s: %d, want %d", args.FeatureType, name, n, want)
				}
				if took := time.Since(start); fastest == 0 || took < fastest {
					fastest = took
				}
			}
			if fastest > time.Second {
				t.Errorf("%s, %s took %v", args.FeatureType, name, fastest)
			}
		}
	}
}

func TestExecuteQueryGeoFeaturesSetsRLSContext(t *testing.T) {
	pool := testdb.Open(t)
	userID := insertActivityToolUser(t, pool)
	activityID := insertActivityToolActivity(t, pool, userID, "Summit Tour")
	if _, err := pool.Exec(context.Background(), `UPDATE activities SET sport_type = 'hiking', started_at = '2025-07-01T10:00:00Z' WHERE id = $1`, activityID); err != nil {
		t.Fatalf("update activity: %v", err)
	}
	if _, err := pool.Exec(context.Background(), `
		INSERT INTO activity_geo_tags (activity_id, category, name, ele_m)
		VALUES ($1, 'summit', 'Test Summit', 1234)
	`, activityID); err != nil {
		t.Fatalf("insert geo tag: %v", err)
	}

	result, err := executeQueryGeoFeatures(context.Background(), readerDeps(t, &database.DB{Pool: pool}), userID, json.RawMessage(`{
		"feature_type": "summit",
		"date_from": "2025-01-01",
		"date_to": "2025-12-31",
		"limit": 10
	}`))
	if err != nil {
		t.Fatalf("executeQueryGeoFeatures: %v", err)
	}
	out := result.(map[string]any)
	if out["total_count"] != int64(1) {
		t.Fatalf("total_count = %v, want 1", out["total_count"])
	}
	features := out["features"].([]map[string]any)
	if features[0]["ele"] != float64(1234) {
		t.Fatalf("ele = %v, want ele_m fallback", features[0]["ele"])
	}
	if features[0]["activity_id"] != activityID || features[0]["sport_type"] != "hiking" {
		t.Fatalf("feature activity fields = %#v", features[0])
	}
}

func TestBuildSearchPOIsNearbySQLDoesNotUseUserFilter(t *testing.T) {
	radius := 1000
	limitArg := 500
	sql, params, err := buildSearchPOIsNearbySQL(searchPOIsNearbyArgs{
		Lat: 47.2, Lng: 11.4, RadiusM: &radius, Category: "summit", Limit: &limitArg,
	})
	if err != nil {
		t.Fatalf("buildSearchPOIsNearbySQL returned error: %v", err)
	}
	if strings.Contains(sql, "user_id") {
		t.Fatalf("shared OSM POI SQL must not use user_id:\n%s", sql)
	}
	if !strings.Contains(sql, "ST_PointOnSurface(p.geom)") || !strings.Contains(sql, "FROM osm_pois") || !strings.Contains(sql, "category = $4") {
		t.Fatalf("unexpected POI SQL:\n%s", sql)
	}
	if params[len(params)-1] != 100 {
		t.Fatalf("limit param = %v, want clamp to 100", params[len(params)-1])
	}
}

func TestBuildSearchPOIsNearbyFindsPrivateParkingAtItsEdge(t *testing.T) {
	ctx := t.Context()
	tx, err := testdb.Open(t).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `
		INSERT INTO osm_pois (osm_id, osm_type, name, category, type, tags, geom)
		VALUES (9811008,'W','Zzlot','parking','amenity','{"access":"private"}',
		        ST_GeomFromText('POLYGON((20 20,24 20,24 21,21 21,21 24,20 24,20 20))',4326))`); err != nil {
		t.Fatal(err)
	}
	radius := 1
	query, params, err := buildSearchPOIsNearbySQL(searchPOIsNearbyArgs{
		Lat: 20, Lng: 24, RadiusM: &radius, Category: "parking",
	})
	if err != nil {
		t.Fatal(err)
	}
	var name string
	var lat, lng, distance float64
	err = tx.QueryRow(ctx, query, params...).Scan(&name, nil, nil, nil, &lat, &lng, &distance)
	if err != nil || name != "Zzlot" || lat != 22.5 || lng != 20.5 || distance != 0 {
		t.Errorf("nearby parking: %s (%g, %g) %gm, %v", name, lat, lng, distance, err)
	}
}

func TestBuildSearchPOIsNearbyRejectsOutOfRangeCoordinates(t *testing.T) {
	if _, _, err := buildSearchPOIsNearbySQL(searchPOIsNearbyArgs{Lat: 91, Lng: 11.4}); err == nil {
		t.Fatal("buildSearchPOIsNearbySQL accepted invalid coordinates")
	}
}

func TestBuildSearchTrailsSQLDifficultyFilters(t *testing.T) {
	sql, params, err := buildSearchTrailsByDifficultySQL(searchTrailsByDifficultyArgs{
		Lat: 47.2, Lng: 11.4, MaxSacScale: "demanding_mountain_hiking", MaxMTBScale: "S2", Surface: "gravel",
	}, []string{"0", "1-", "2+", "1.5", "0;2", "2;3", "3-", "6", "unknown"})
	if err != nil {
		t.Fatalf("buildSearchTrailsByDifficultySQL returned error: %v", err)
	}
	for _, want := range []string{
		"FROM osm_ways",
		"sac_scale = ANY($4)",
		"mtb_scale = ANY($5)",
		"surface = $6",
	} {
		if !strings.Contains(sql, want) {
			t.Fatalf("SQL missing %q:\n%s", want, sql)
		}
	}
	mtbValues, ok := params[4].([]string)
	if !ok {
		t.Fatalf("mtb param type = %T, want []string", params[4])
	}
	if want := []string{"0", "1-", "2+", "1.5", "0;2"}; !slices.Equal(mtbValues, want) {
		t.Fatalf("mtb values = %q, want %q", mtbValues, want)
	}
}

func TestSearchTrailsReadsGradedMTBScales(t *testing.T) {
	pool, ctx := testdb.Open(t), context.Background()
	const easy, hard = -7000201, -7000202
	for id, scale := range map[int64]string{easy: "1+", hard: "2-3"} {
		if _, err := pool.Exec(ctx, `
			INSERT INTO osm_ways (osm_id, highway, mtb_scale, geom)
			VALUES ($1, 'path', $2, ST_GeomFromText('LINESTRING(-125.01 -48.5, -125 -48.5)', 4326))`, id, scale); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM osm_ways WHERE osm_id = ANY($1)`, []int64{easy, hard})
	})
	trails := readAs(t, nil)("00000000-0000-4000-8000-000000000001", "search_trails_by_difficulty",
		`{"lat": -48.5, "lng": -125, "max_mtb_scale": "S2"}`)["trails"].([]map[string]any)
	if len(trails) != 1 || trails[0]["mtb_scale"] != "1+" {
		t.Errorf("trails up to S2 = %v, want only the one with 1+", trails)
	}
}

func TestBuildSearchTrailsSQLRejectsInvalidDifficulty(t *testing.T) {
	if _, _, err := buildSearchTrailsByDifficultySQL(searchTrailsByDifficultyArgs{
		Lat: 47.2, Lng: 11.4, MaxSacScale: "not-a-scale",
	}, nil); err == nil {
		t.Fatal("buildSearchTrailsByDifficultySQL accepted invalid SAC scale")
	}
	if _, _, err := buildSearchTrailsByDifficultySQL(searchTrailsByDifficultyArgs{
		Lat: 47.2, Lng: 11.4, MaxMTBScale: "S9",
	}, nil); err == nil {
		t.Fatal("buildSearchTrailsByDifficultySQL accepted invalid MTB scale")
	}
}

func fixedAgentToolDay() (time.Time, error) { return calendar.Day(fixedAgentToolNow()), nil }

// fixturePlaces is the query of executeQueryGeoFeatures without corrected zones.
func fixturePlaces(userID string, args queryGeoFeaturesArgs, now time.Time) (geoVisits, error) {
	selection, err := args.selection(func() (time.Time, error) { return calendar.Day(now), nil })
	if err != nil {
		return geoVisits{}, err
	}
	return buildGeoVisitsSQL(userID, selection, database.OutingCalendar{}), nil
}

func fixedAgentToolNow() time.Time {
	return time.Date(2026, 5, 12, 12, 0, 0, 0, time.UTC)
}
