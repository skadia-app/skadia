package strava

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
)

func TestStravaRouteTypeToSportTuple(t *testing.T) {
	tests := []struct {
		name      string
		input     string
		wantSport string
		wantSub   string
		wantElec  bool
	}{
		{name: "run", input: "run", wantSport: "running", wantSub: ""},
		{name: "running", input: "running", wantSport: "running", wantSub: ""},
		{name: "trail run", input: "trail run", wantSport: "running", wantSub: "trail"},
		{name: "trail running", input: "trail running", wantSport: "running", wantSub: "trail"},
		{name: "trailrun", input: "trailrun", wantSport: "running", wantSub: "trail"},
		{name: "ride", input: "ride", wantSport: "cycling", wantSub: ""},
		{name: "e bike ride", input: "e-bike ride", wantSport: "cycling", wantSub: "", wantElec: true},
		{name: "e mountain bike ride", input: "e-mountain bike ride", wantSport: "cycling", wantSub: "mountain", wantElec: true},
		{name: "cycling", input: "cycling", wantSport: "cycling", wantSub: ""},
		{name: "bike", input: "bike", wantSport: "cycling", wantSub: ""},
		{name: "hike", input: "hike", wantSport: "hiking", wantSub: ""},
		{name: "hiking", input: "hiking", wantSport: "hiking", wantSub: ""},
		{name: "walk", input: "walk", wantSport: "walking", wantSub: ""},
		{name: "walking", input: "walking", wantSport: "walking", wantSub: ""},
		{name: "alpine ski", input: "alpine ski", wantSport: "alpine_skiing", wantSub: ""},
		{name: "skiing", input: "skiing", wantSport: "alpine_skiing", wantSub: ""},
		{name: "mixed case and whitespace", input: " Trail Run ", wantSport: "running", wantSub: "trail"},
		{name: "unknown", input: "pickleball", wantSport: "unknown", wantSub: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotSport, gotSub, gotElec := stravaRouteTypeToSport(tt.input)
			if gotSport != tt.wantSport || ptrStringValue(gotSub) != tt.wantSub || gotElec != tt.wantElec {
				t.Fatalf("stravaRouteTypeToSport(%q) = %s/%s electric=%v, want %s/%s electric=%v",
					tt.input, gotSport, ptrStringValue(gotSub), gotElec, tt.wantSport, tt.wantSub, tt.wantElec)
			}
		})
	}
}

func ptrStringValue(v *string) string {
	if v == nil {
		return ""
	}
	return *v
}

// A route whose sport the export does not name is imported and reported.
func TestRoutesImporterReportsMissingSport(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	owner := insertStravaTestUser(t, db)
	dir := t.TempDir()
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "routes"), 0o755); err != nil {
		t.Fatal(err)
	}
	track := func(lat string) string {
		return `<gpx version="1.1" creator="test" xmlns="http://www.topografix.com/GPX/1/1"><trk><trkseg>` +
			`<trkpt lat="` + lat + `0" lon="1.0"/><trkpt lat="` + lat + `5" lon="1.1"/></trkseg></trk></gpx>`
	}
	write("routes.csv", "Route ID,Route Name,Filename,Sport Type\n1,Known,routes/1.gpx,Run\n2,Unnamed,routes/2.gpx,\n")
	write("routes/1.gpx", track("1."))
	write("routes/2.gpx", track("5."))
	result, err := (&RoutesImporter{}).Import(t.Context(), ImportParams{Source: NewDirSource(dir), UserID: owner, DB: db})
	want := []importutil.ReviewNote{{Reason: importutil.ReviewRouteSport, Count: 1, Names: []string{"Unnamed"}}}
	if err != nil || result.Imported != 2 || len(result.Errors) != 0 || !reflect.DeepEqual(result.Review, want) {
		t.Fatalf("import: %+v %v", result, err)
	}
}

func TestStravaRouteGPXTypeToSport(t *testing.T) {
	for _, tc := range []struct{ raw, sport, sub string }{
		{"mountain_biking", "cycling", "mountain"},
		{"Trail Run", "running", "trail"},
		{"9", "unknown", ""},
		{"", "unknown", ""},
	} {
		sport, sub, _ := stravaRouteGPXTypeToSport(tc.raw)
		if sport != tc.sport || ptrStringValue(sub) != tc.sub {
			t.Errorf("stravaRouteGPXTypeToSport(%q) = %s/%s, want %s/%s", tc.raw, sport, ptrStringValue(sub), tc.sport, tc.sub)
		}
	}
}

func TestRoutesAreIdentifiedByFile(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	userID := insertStravaTestUser(t, db)
	otherUserID := insertStravaTestUser(t, db)
	dir := t.TempDir()
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	importRoutes := func(csv string, imported, skipped int) {
		t.Helper()
		// The empty column must not hide the one with the file names.
		write("routes.csv", "Filename,Route Name,Route Filename\n,"+strings.ReplaceAll(strings.TrimSpace(csv), "\n", "\n,"))
		result, err := (&RoutesImporter{}).Import(t.Context(), ImportParams{Source: NewDirSource(dir), DB: db, UserID: userID})
		if err != nil || len(result.Errors) != 0 || result.Imported != imported || result.Skipped != skipped {
			t.Fatalf("import = %+v, error %v, want %d imported and %d skipped", result, err, imported, skipped)
		}
	}
	expect := func(want map[string]string) {
		t.Helper()
		rows, err := db.Pool.Query(t.Context(), `SELECT source_id, name || ' ' || sport_type FROM planned_routes WHERE user_id = $1`, userID)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		got := map[string]string{}
		for rows.Next() {
			var id, route string
			if err := rows.Scan(&id, &route); err != nil {
				t.Fatal(err)
			}
			got[id] = route
		}
		if err := rows.Err(); err != nil || !maps.Equal(got, want) {
			t.Fatalf("routes = %v, error %v, want %v", got, err, want)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "routes"), 0o700); err != nil {
		t.Fatal(err)
	}
	for i, sport := range []string{"cycling", "hiking", "running"} {
		write(fmt.Sprintf("routes/%d.gpx", 1001+i), fmt.Sprintf(`<gpx><trk><type>%s</type><trkseg>
			<trkpt lat="-51.%d00" lon="-141.7"><ele>5</ele></trkpt><trkpt lat="-51.%d10" lon="-141.7"><ele>9</ele></trkpt>
			</trkseg></trk></gpx>`, sport, i+1, i+1))
	}

	importRoutes("Synthetic loop,routes/1001.gpx\nSynthetic loop,routes/1002.gpx\n", 2, 0)
	expect(map[string]string{"1001": "Synthetic loop cycling", "1002": "Synthetic loop hiking"})

	// A renamed route is the same route.
	importRoutes("Another name,routes/1001.gpx\nSynthetic loop,routes/1002.gpx\n", 0, 2)

	// A route imported under its name gets the ID, and only for this account.
	// Its geometry was edited, so nothing but the name links it to the file.
	for _, id := range []string{userID, otherUserID} {
		if _, err := db.Pool.Exec(t.Context(), `INSERT INTO planned_routes (user_id, name, sport_type, profile, geometry, waypoints, segments, source_platform, source_id)
			VALUES ($1, 'Old route', 'running', 'outdoor', ST_GeomFromText('LINESTRING(-141.7 -51.305, -141.7 -51.32)', 4326), '[]', '[]', 'strava', 'Old route')`, id); err != nil {
			t.Fatal(err)
		}
	}
	importRoutes("Old route,routes/1003.gpx\n", 0, 1)
	var version int
	if err := db.Pool.QueryRow(t.Context(), `SELECT version FROM planned_routes WHERE user_id = $1 AND source_id = '1003'`, userID).Scan(&version); err != nil || version != 1 {
		t.Fatalf("version of the renamed route = %d, error %v, want 1", version, err)
	}
	expect(map[string]string{"1001": "Synthetic loop cycling", "1002": "Synthetic loop hiking", "1003": "Old route running"})
	var untouched bool
	if err := db.Pool.QueryRow(t.Context(), `SELECT source_id = 'Old route' FROM planned_routes WHERE user_id = $1`, otherUserID).Scan(&untouched); err != nil || !untouched {
		t.Fatalf("route of another account untouched = %v, error %v", untouched, err)
	}
}

func TestNamedRouteKeepsItsCourse(t *testing.T) {
	db := &database.DB{Pool: testdb.Open(t)}
	userID := insertStravaTestUser(t, db)
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "routes"), 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	importRoutes := func(csv string) *ImportResult {
		t.Helper()
		write("routes.csv", "Route Name,Route Filename\n"+csv)
		result, err := (&RoutesImporter{}).Import(t.Context(), ImportParams{Source: NewDirSource(dir), DB: db, UserID: userID})
		if err != nil || len(result.Errors) != 0 {
			t.Fatalf("import = %+v, error %v", result, err)
		}
		return result
	}
	for i := 1; i <= 2; i++ {
		write(fmt.Sprintf("routes/200%d.gpx", i), fmt.Sprintf(`<gpx><trk><type>cycling</type><trkseg>
			<trkpt lat="-52.%d00" lon="-142.7"></trkpt><trkpt lat="-52.%d10" lon="-142.7"></trkpt></trkseg></trk></gpx>`, i, i))
	}
	importRoutes("Synthetic loop,routes/2002.gpx\n")
	// As stored by a version that identified routes by their name.
	if _, err := db.Pool.Exec(t.Context(), `UPDATE planned_routes SET source_id = name WHERE user_id = $1`, userID); err != nil {
		t.Fatal(err)
	}
	// The route has been renamed since, and a new one has its old name.
	if r := importRoutes("Synthetic loop,routes/2001.gpx\nFormer loop,routes/2002.gpx\n"); r.Imported != 1 || r.Skipped != 1 {
		t.Fatalf("import = %+v, want the new route imported", r)
	}
	var kept, added bool
	if err := db.Pool.QueryRow(t.Context(), `SELECT
		bool_or(source_id = '2002' AND ST_Y(ST_StartPoint(ST_GeometryN(geometry, 1))) = -52.2),
		bool_or(source_id = '2001' AND ST_Y(ST_StartPoint(ST_GeometryN(geometry, 1))) = -52.1)
		FROM planned_routes WHERE user_id = $1`, userID).Scan(&kept, &added); err != nil || !kept || !added {
		t.Fatalf("stored route has its ID = %v, new route stored = %v, error %v", kept, added, err)
	}
	// A stored route that is gone from the export keeps its name when a route in
	// another area has it now.
	if _, err := db.Pool.Exec(t.Context(), `UPDATE planned_routes SET source_id = 'Synthetic loop' WHERE user_id = $1 AND source_id = '2002'`, userID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Pool.Exec(t.Context(), `DELETE FROM planned_routes WHERE user_id = $1 AND source_id = '2001'`, userID); err != nil {
		t.Fatal(err)
	}
	if r := importRoutes("Synthetic loop,routes/2001.gpx\n"); r.Imported != 1 {
		t.Fatalf("import = %+v, want the route of the other area imported", r)
	}
}
