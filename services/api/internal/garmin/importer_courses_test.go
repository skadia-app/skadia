package garmin

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/proto"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func TestGarminCourseTypeToSportTuple(t *testing.T) {
	tests := []struct {
		name      string
		input     string
		wantSport string
		wantSub   string
	}{
		{name: "cycling", input: "cycling", wantSport: "cycling"},
		{name: "road cycling", input: "road_cycling", wantSport: "cycling", wantSub: "road"},
		{name: "road biking", input: "road_biking", wantSport: "cycling", wantSub: "road"},
		{name: "course type is normalized before alias lookup", input: " Mountain_Biking ", wantSport: "cycling", wantSub: "mountain"},
		{name: "mountain biking", input: "mountain_biking", wantSport: "cycling", wantSub: "mountain"},
		{name: "gravel cycling", input: "gravel_cycling", wantSport: "cycling", wantSub: "gravel_cycling"},
		{name: "running", input: "running", wantSport: "running"},
		{name: "trail running", input: "trail_running", wantSport: "running", wantSub: "trail"},
		{name: "hiking", input: "hiking", wantSport: "hiking"},
		{name: "walking", input: "walking", wantSport: "walking"},
		{name: "swimming", input: "swimming", wantSport: "swimming"},
		{name: "skiing", input: "skiing", wantSport: "alpine_skiing"},
		{name: "cross country skiing", input: "cross_country_skiing", wantSport: "cross_country_skiing"},
		{name: "canonical direct type key", input: "archery", wantSport: "archery"},
		{name: "new FIT direct type key", input: "canoeing", wantSport: "canoeing"},
		{name: "wheelchair raw type key", input: "wheelchair_push_run", wantSport: "wheelchair_push", wantSub: "run_speed"},
		{name: "broad water bucket stays unknown", input: "water_sport", wantSport: "unknown"},
		{name: "unknown", input: "definitely_unknown", wantSport: "unknown"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotSport, gotSub, gotPatch := garminCourseTypeToSport(tt.input)
			if gotSport != tt.wantSport || ptrStringValue(gotSub) != tt.wantSub {
				t.Fatalf("garminCourseTypeToSport(%q) = %s/%s, want %s/%s",
					tt.input, gotSport, ptrStringValue(gotSub), tt.wantSport, tt.wantSub)
			}
			if gotPatch.IsElectric != nil {
				t.Fatalf("garminCourseTypeToSport(%q) electric patch = %#v, want nil", tt.input, gotPatch.IsElectric)
			}
		})
	}
}

func TestGarminCourseTypeToSportPreservesElectricPatch(t *testing.T) {
	gotSport, gotSub, gotPatch := garminCourseTypeToSport("e_biking")
	if gotSport != "cycling" || ptrStringValue(gotSub) != "" {
		t.Fatalf("garminCourseTypeToSport(e_biking) = %s/%s, want cycling/", gotSport, ptrStringValue(gotSub))
	}
	if gotPatch.IsElectric == nil || !*gotPatch.IsElectric {
		t.Fatalf("IsElectric patch = %#v, want true", gotPatch.IsElectric)
	}
}

func writeGarminCourseFixture(t *testing.T, dir, relPath, content string) {
	t.Helper()
	full := filepath.Join(dir, relPath)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", full, err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", full, err)
	}
}

func garminCoursesTestDB(t *testing.T) (*database.DB, string) {
	t.Helper()
	pool := testdb.Open(t)
	ctx := context.Background()

	userID := uuid.NewString()
	if _, err := pool.Exec(ctx,
		`INSERT INTO users (id, username, email, email_verified, registration_source)
		 VALUES ($1, $2, $3, true, 'test')`,
		userID, "garmin-course-"+userID[:8], "garmin-course-"+userID[:8]+"@example.com"); err != nil {
		t.Fatalf("insert test user: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, userID)
	})
	return &database.DB{Pool: pool}, userID
}

func TestCoursesImporterDetectBothLocations(t *testing.T) {
	sampleJSON := `[{"courseName":"Ridge Loop","courseType":"hiking","geoPoints":[{"latitude":47.1,"longitude":11.1,"elevation":900},{"latitude":47.2,"longitude":11.2,"elevation":1100}]}]`

	t.Run("current DI_CONNECT prefix", func(t *testing.T) {
		dir := t.TempDir()
		writeGarminCourseFixture(t, dir, filepath.Join("DI_CONNECT", "DI-Connect-Routing", "athlete_courses_1.json"), sampleJSON)

		imp := &CoursesImporter{}
		avail, count, err := imp.Detect(NewDirSource(dir))
		if err != nil {
			t.Fatalf("Detect: %v", err)
		}
		if !avail || count != 1 {
			t.Fatalf("Detect = (%v, %d), want (true, 1)", avail, count)
		}
	})

	t.Run("legacy root DI-Connect-Routing location", func(t *testing.T) {
		dir := t.TempDir()
		writeGarminCourseFixture(t, dir, filepath.Join("DI-Connect-Routing", "athlete_courses_1.json"), sampleJSON)

		imp := &CoursesImporter{}
		avail, count, err := imp.Detect(NewDirSource(dir))
		if err != nil {
			t.Fatalf("Detect: %v", err)
		}
		if !avail || count != 1 {
			t.Fatalf("Detect = (%v, %d), want (true, 1)", avail, count)
		}
	})

	t.Run("both locations present", func(t *testing.T) {
		dir := t.TempDir()
		writeGarminCourseFixture(t, dir, filepath.Join("DI_CONNECT", "DI-Connect-Routing", "athlete_courses_1.json"), sampleJSON)
		writeGarminCourseFixture(t, dir, filepath.Join("DI-Connect-Routing", "athlete_courses_2.json"), sampleJSON)

		imp := &CoursesImporter{}
		avail, count, err := imp.Detect(NewDirSource(dir))
		if err != nil {
			t.Fatalf("Detect: %v", err)
		}
		if !avail || count != 2 {
			t.Fatalf("Detect = (%v, %d), want (true, 2)", avail, count)
		}
	})
}

func TestCourseWaypointsJSON(t *testing.T) {
	raw := `[
		{"name":"Spring Fountain","coursePointType":"WATER","latitude":47.15,"longitude":11.25,"elevation":850},
		{"pointName":"High Pass","lat":47.20,"lon":11.30,"type":{"typeId":1,"typeKey":"SUMMIT"}},
		{"latitude":47.25,"longitude":11.35,"information":{"name":"Trail Shelter","coursePointType":"REST_AREA"}},
		{"name":"Missing Coords","coursePointType":"GENERIC"},
		{"name":"Text Coords","latitude":"47.1","longitude":"11.2"},
		"no object"
	]`
	var pts garminCoursePoints
	if err := json.Unmarshal([]byte(raw), &pts); err != nil {
		t.Fatalf("unmarshal coursePoints: %v", err)
	}

	track := []GarminGeoPoint{{Latitude: 47.1, Longitude: 11.1}, {Latitude: 47.2, Longitude: 11.3}, {Latitude: 47.3, Longitude: 11.4}}
	if got := courseWaypointsJSON(track, nil); got != "[]" {
		t.Fatalf("waypoints without markers = %s, want none", got)
	}
	gotJSON := courseWaypointsJSON(track, pts)
	var wps []model.RouteWaypoint
	if err := json.Unmarshal([]byte(gotJSON), &wps); err != nil {
		t.Fatalf("unmarshal waypoints JSON %s: %v", gotJSON, err)
	}
	if len(wps) != 5 {
		t.Fatalf("len(waypoints) = %d, want 5 (start, 3 markers, end)", len(wps))
	}
	if wps[0].Type != "start" || wps[0].LatLng != [2]float64{47.1, 11.1} || wps[4].Type != "end" || wps[4].LatLng != [2]float64{47.3, 11.4} {
		t.Fatalf("ends = %+v and %+v, want the ends of the track", wps[0], wps[4])
	}
	wps = wps[1:4]

	if wps[0].LatLng != [2]float64{47.15, 11.25} || wps[0].Type != "via" ||
		ptrStringValue(wps[0].POIName) != "Spring Fountain" || ptrStringValue(wps[0].POIType) != "water" {
		t.Fatalf("wp[0] = %+v", wps[0])
	}
	if wps[1].LatLng != [2]float64{47.20, 11.30} ||
		ptrStringValue(wps[1].POIName) != "High Pass" || ptrStringValue(wps[1].POIType) != "summit" {
		t.Fatalf("wp[1] = %+v", wps[1])
	}
	if wps[2].LatLng != [2]float64{47.25, 11.35} ||
		ptrStringValue(wps[2].POIName) != "Trail Shelter" || ptrStringValue(wps[2].POIType) != "rest_area" {
		t.Fatalf("wp[2] = %+v", wps[2])
	}
	for i, wp := range wps {
		if wp.ID == "" {
			t.Fatalf("wp[%d].ID is empty", i)
		}
	}
}

func TestCourseFileWithUnexpectedMarkersStaysReadable(t *testing.T) {
	var course GarminCourse
	raw := `{"courseName":"Loop","coursePoints":[{"latitude":47.1,"longitude":11.1,"information":"Hut","distance":"far"}],"geoPoints":[]}`
	if err := json.Unmarshal([]byte(raw), &course); err != nil {
		t.Fatal(err)
	}
	if len(course.CoursePoints) != 1 || course.CoursePoints[0].label() != "Hut" {
		t.Errorf("markers = %+v", course.CoursePoints)
	}
	if err := json.Unmarshal([]byte(`{"courseName":"Loop","coursePoints":{"unexpected":true}}`), &course); err != nil {
		t.Error(err)
	}
}

func TestCoursesImporterImportPreservesSameNameCoursesRoadBikingAndWaypoints(t *testing.T) {
	db, userID := garminCoursesTestDB(t)
	ctx := context.Background()

	dir := t.TempDir()
	coursesJSON := `[
		{
			"courseName": "Valley Loop",
			"courseType": "road_biking",
			"elevationGainMeter": 420,
			"elevationLossMeter": 420,
			"geoPoints": [
				{"latitude": 47.0000, "longitude": 11.0000, "elevation": 600},
				{"latitude": 47.0100, "longitude": 11.0200, "elevation": 750},
				{"latitude": 47.0200, "longitude": 11.0100, "elevation": 600}
			],
			"coursePoints": [
				{"name": "Fountain", "coursePointType": "WATER", "latitude": 47.0100, "longitude": 11.0200}
			]
		},
		{
			"courseName": "Valley Loop",
			"courseType": "mountain_biking",
			"elevationGainMeter": 680,
			"elevationLossMeter": 680,
			"geoPoints": [
				{"latitude": 48.0000, "longitude": 12.0000, "elevation": 500},
				{"latitude": 48.0150, "longitude": 12.0250, "elevation": 900},
				{"latitude": 48.0300, "longitude": 12.0100, "elevation": 500}
			]
		},
		{
			"courseId": 900123,
			"courseName": "Legacy Ridge",
			"courseType": "hiking",
			"elevationGainMeter": 310,
			"elevationLossMeter": 310,
			"geoPoints": [
				{"latitude": 46.5000, "longitude": 10.5000, "elevation": 1200},
				{"latitude": 46.5100, "longitude": 10.5100, "elevation": 1510}
			]
		}
	]`
	writeGarminCourseFixture(t, dir, filepath.Join("DI_CONNECT", "DI-Connect-Routing", "athlete_courses_1.json"), coursesJSON)

	imp := &CoursesImporter{}
	res, err := imp.Import(ctx, ImportParams{
		Source: NewDirSource(dir),
		DB:     db,
		UserID: userID,
	})
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if res.Imported != 3 || res.Skipped != 0 || len(res.Errors) != 0 {
		t.Fatalf("first import = %+v, want imported=3 skipped=0 errors=0", res)
	}

	routes, _, err := db.ListRoutes(ctx, userID, 50, 0, database.RouteListFilters{})
	if err != nil {
		t.Fatalf("ListRoutes: %v", err)
	}
	if len(routes) != 3 {
		t.Fatalf("len(routes) = %d, want 3", len(routes))
	}

	var foundRoad, foundMTB, foundLegacy bool
	for _, r := range routes {
		full, err := db.GetRoute(ctx, r.ID, userID)
		if err != nil {
			t.Fatalf("GetRoute(%s): %v", r.ID, err)
		}
		switch {
		case full.Name == "Valley Loop" && full.SportType == "cycling" && ptrStringValue(full.SubType) == "road":
			foundRoad = true
			if len(full.Waypoints) != 3 {
				t.Fatalf("road course waypoints = %d, want 3", len(full.Waypoints))
			}
			if ptrStringValue(full.Waypoints[1].POIName) != "Fountain" || ptrStringValue(full.Waypoints[1].POIType) != "water" {
				t.Fatalf("road course waypoint = %+v", full.Waypoints[1])
			}
		case full.Name == "Valley Loop" && full.SportType == "cycling" && ptrStringValue(full.SubType) == "mountain":
			foundMTB = true
		case full.Name == "Legacy Ridge" && full.SportType == "hiking":
			foundLegacy = true
		}
	}
	if !foundRoad || !foundMTB || !foundLegacy {
		t.Fatalf("foundRoad=%v foundMTB=%v foundLegacy=%v, want all true", foundRoad, foundMTB, foundLegacy)
	}

	// Re-importing the same export must skip all three as duplicates.
	res2, err := imp.Import(ctx, ImportParams{
		Source: NewDirSource(dir),
		DB:     db,
		UserID: userID,
	})
	if err != nil {
		t.Fatalf("second Import: %v", err)
	}
	if res2.Imported != 0 || res2.Skipped != 3 || len(res2.Errors) != 0 {
		t.Fatalf("second import = %+v, want imported=0 skipped=3 errors=0", res2)
	}
}

func TestCourseFITKeepsMarkers(t *testing.T) {
	db, userID := garminGearTestDB(t)
	ctx := context.Background()
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), `DELETE FROM routes WHERE user_id = $1`, userID)
	})
	if _, err := processCourseFIT(ctx, db, &archiveOnly{}, syntheticCourseFIT(t), userID); err != nil {
		t.Fatal(err)
	}
	routes, _, err := db.ListRoutes(ctx, userID, 10, 0, database.RouteListFilters{})
	if err != nil || len(routes) != 1 {
		t.Fatalf("routes = %d, %v", len(routes), err)
	}
	route, err := db.GetRoute(ctx, routes[0].ID, userID)
	if err != nil {
		t.Fatal(err)
	}
	if wps := route.Waypoints; len(wps) != 3 || wps[0].Type != "start" || wps[2].Type != "end" ||
		ptrStringValue(wps[1].POIName) != "Spring" || ptrStringValue(wps[1].POIType) != "water" {
		t.Errorf("waypoints = %+v, want the marker between start and end", wps)
	}
}

func syntheticCourseFIT(t *testing.T) []byte {
	t.Helper()
	messages := []proto.Message{
		syntheticFileID(typedef.FileCourse, time.Date(2026, 5, 1, 8, 0, 0, 0, time.UTC)),
		mesgdef.NewCourse(nil).SetName("Test course").SetSport(typedef.SportCycling).ToMesg(nil),
	}
	for i := range 3 {
		messages = append(messages, mesgdef.NewRecord(nil).SetPositionLat(int32(1_000_000+i*10_000)).SetPositionLong(int32(2_000_000+i*10_000)).ToMesg(nil))
	}
	messages = append(messages, mesgdef.NewCoursePoint(nil).SetName("Spring").SetType(typedef.CoursePointWater).
		SetPositionLat(1_010_000).SetPositionLong(2_010_000).ToMesg(nil))
	data, err := encodeSyntheticFIT(messages)
	if err != nil {
		t.Fatal(err)
	}
	return data
}
