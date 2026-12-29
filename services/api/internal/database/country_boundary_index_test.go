package database

import (
	"cmp"
	"context"
	"math"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/osm"
)

// countryIndexTestLockKey serializes the tests of the osm, database, handler
// and migrations packages that touch the country boundary tables; their
// packages may run in parallel against one test database. Test-only key.
const countryIndexTestLockKey int64 = 0x7465737463696478

// lockCountryIndexTests holds the test lock on a dedicated connection until
// the test ends. Take it before beginning the test's transaction.
func lockCountryIndexTests(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire lock connection: %v", err)
	}
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock($1)`, countryIndexTestLockKey); err != nil {
		conn.Release()
		t.Fatalf("lock country index tests: %v", err)
	}
	t.Cleanup(func() {
		_, _ = conn.Exec(context.Background(), `SELECT pg_advisory_unlock($1)`, countryIndexTestLockKey)
		conn.Release()
	})
}

// Additional synthetic countries for the index lookups, west of the
// country_boundaries_test.go fixtures:
//
//   - Roundland (AU): 801 vertices on a circle, oblique edges.
//   - Zigland (ZA) and Zagland (ZB): two neighbours sharing a zigzag border
//     of 201 vertices with irregular coordinates.
const roundlandSQL = `ST_Buffer(ST_SetSRID(ST_MakePoint(150.123456789, -45.987654321), 4326), 2, 'quad_segs=200')`

type testPoint struct{ lng, lat float64 }

// zigzagBorder returns the shared border of Zigland and Zagland, south to
// north.
func zigzagBorder() []testPoint {
	pts := make([]testPoint, 201)
	for i := range pts {
		fi := float64(i)
		pts[i] = testPoint{
			lng: 140.1234567891 + 0.0371234567*math.Sin(fi*0.7) + 0.0001234567*fi,
			lat: -30.9876543219 + 0.0123456789*fi,
		}
	}
	return pts
}

func wktPolygon(ring []testPoint) string {
	var b strings.Builder
	b.WriteString("POLYGON((")
	for i, p := range ring {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(strconv.FormatFloat(p.lng, 'g', -1, 64))
		b.WriteByte(' ')
		b.WriteString(strconv.FormatFloat(p.lat, 'g', -1, 64))
	}
	b.WriteString("))")
	return b.String()
}

// zigzagCountries returns Zigland (west of the border) and Zagland (east).
func zigzagCountries() (zig, zag string) {
	border := zigzagBorder()
	south, north := border[0].lat, border[len(border)-1].lat
	west := slices.Clone(border)
	west = append(west, testPoint{139.1, north}, testPoint{139.1, south}, border[0])
	east := slices.Clone(border)
	east = append(east, testPoint{141.1, north}, testPoint{141.1, south}, border[0])
	return wktPolygon(west), wktPolygon(east)
}

// commitCountryIndexFixtures commits the six country fixtures (Testland A,
// Enclave E, Testland B, Roundland, Zigland, Zagland) and, with build, builds
// their index through osm.RefreshCountryBoundaryIndex. The rows and their
// index rows are removed when the test ends.
func commitCountryIndexFixtures(t *testing.T, pool *pgxpool.Pool, build bool) {
	t.Helper()
	ctx := context.Background()
	lockCountryIndexTests(t, pool)
	remove := func() {
		if _, err := pool.Exec(context.Background(),
			`DELETE FROM public.osm_boundaries WHERE osm_id BETWEEN 990000001 AND 990000099`); err != nil {
			t.Fatalf("remove fixtures: %v", err)
		}
		if _, err := osm.RefreshCountryBoundaryIndex(context.Background(), pool, true); err != nil {
			t.Fatalf("refresh after removing fixtures: %v", err)
		}
	}
	remove()
	t.Cleanup(remove)
	zig, zag := zigzagCountries()
	if _, err := pool.Exec(ctx, `
		INSERT INTO public.osm_boundaries (osm_id, name, boundary_type, admin_level, country_code, source_region, geom) VALUES
			(990000001, 'Testland A', 'administrative', 2, NULL, 'new-zealand', ST_GeomFromText($1, 4326)),
			(990000002, 'Enclave E', 'administrative', 2, NULL, 'new-zealand', ST_GeomFromText($2, 4326)),
			(990000003, 'Testland B', 'administrative', 2, 'pe', 'new-zealand', ST_GeomFromText($3, 4326)),
			(990000004, 'Roundland', 'administrative', 2, 'AU', 'region-x', `+roundlandSQL+`),
			(990000005, 'Zigland', 'administrative', 2, 'ZA', 'region-x', ST_GeomFromText($4, 4326)),
			(990000006, 'Zagland', 'administrative', 2, 'ZB', 'region-x', ST_GeomFromText($5, 4326))`,
		testlandA, enclaveE, testlandB, zig, zag); err != nil {
		t.Fatalf("insert fixtures: %v", err)
	}
	if build {
		if _, err := osm.RefreshCountryBoundaryIndex(ctx, pool, true); err != nil {
			t.Fatalf("refresh country boundary index: %v", err)
		}
	}
}

// countryIndexLookupTx commits and indexes the fixtures and opens a
// rolled-back transaction on them that holds the country tables
// exclusively, so it may also change or drop them.
func countryIndexLookupTx(t *testing.T) (context.Context, pgx.Tx) {
	t.Helper()
	pool := testdb.Open(t)
	commitCountryIndexFixtures(t, pool, true)
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if _, err := tx.Exec(ctx, `LOCK TABLE public.osm_boundaries, public.osm_country_boundary_sources,
		public.osm_country_boundary_edges, public.osm_country_boundary_cells IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatalf("lock country tables: %v", err)
	}
	if n := countIndexedFixtures(t, ctx, tx); n != 6 {
		t.Fatalf("%d of 6 fixtures indexed", n)
	}
	return ctx, tx
}

// countIndexedFixtures counts the fixture rows with a current index row.
func countIndexedFixtures(t *testing.T, ctx context.Context, q countryQuerier) int {
	t.Helper()
	var n int
	if err := q.QueryRow(ctx, `
		SELECT count(*) FROM public.osm_boundaries b
		JOIN public.osm_country_boundary_sources s ON `+osm.CountryBoundaryIndexRowCurrentSQL+`
		WHERE b.osm_id BETWEEN 990000001 AND 990000099 AND b.admin_level = 2`).Scan(&n); err != nil {
		t.Fatalf("count indexed fixtures: %v", err)
	}
	return n
}

func queryTestPoints(t *testing.T, ctx context.Context, tx pgx.Tx, sql string) []testPoint {
	t.Helper()
	rows, err := tx.Query(ctx, sql)
	if err != nil {
		t.Fatalf("query points: %v", err)
	}
	pts, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (testPoint, error) {
		var p testPoint
		return p, r.Scan(&p.lng, &p.lat)
	})
	if err != nil {
		t.Fatalf("collect points: %v", err)
	}
	return pts
}

func gridPoints(minLng, minLat, maxLng, maxLat, step float64) []testPoint {
	var pts []testPoint
	for lng := minLng; lng <= maxLng; lng += step {
		for lat := minLat; lat <= maxLat; lat += step {
			pts = append(pts, testPoint{lng, lat})
		}
	}
	return pts
}

// jitter returns p and p moved by ±d on both axes.
func jitter(pts []testPoint, d float64) []testPoint {
	out := make([]testPoint, 0, 5*len(pts))
	for _, p := range pts {
		out = append(out, p,
			testPoint{p.lng + d, p.lat + d}, testPoint{p.lng - d, p.lat - d},
			testPoint{p.lng + d, p.lat - d}, testPoint{p.lng - d, p.lat + d})
	}
	return out
}

// nearBorderPoints returns points on and beside every third zigzag border
// segment:
// at a quarter and the middle of the segment, moved perpendicular to it by
// distances around the index margin.
func nearBorderPoints() []testPoint {
	border := zigzagBorder()
	offsets := []float64{0, 1e-13, -1e-13, 1e-11, -1e-11, 1e-9, -1e-9, 1e-8, -1e-8, 2e-8, -2e-8, 1e-6, -1e-6, 1e-4, -1e-4}
	var pts []testPoint
	for i := 1; i < len(border); i += 3 {
		a, b := border[i-1], border[i]
		dx, dy := b.lng-a.lng, b.lat-a.lat
		length := math.Hypot(dx, dy)
		nx, ny := -dy/length, dx/length
		for _, f := range []float64{0.25, 0.5} {
			px, py := a.lng+f*dx, a.lat+f*dy
			for _, d := range offsets {
				pts = append(pts, testPoint{px + d*nx, py + d*ny})
			}
		}
	}
	return pts
}

type matchKey struct {
	osmID      int64
	name, code string
}

// matchKeys returns the matched rows, sorted: rows with the same osm_id come
// back in no defined order.
func matchKeys(ms []countryBoundaryMatch) []matchKey {
	keys := make([]matchKey, len(ms))
	for i, m := range ms {
		if m.osmID != nil {
			keys[i].osmID = *m.osmID
		}
		if m.name != nil {
			keys[i].name = *m.name
		}
		keys[i].code = m.row.code()
	}
	slices.SortFunc(keys, func(a, b matchKey) int {
		return cmp.Or(cmp.Compare(a.osmID, b.osmID), cmp.Compare(a.name, b.name), cmp.Compare(a.code, b.code))
	})
	return keys
}

// comparePointLookups checks that the lookup with the index matches exactly
// the rows the lookup on the whole boundaries matches, and picks the same
// country, for every point. It returns the number of index notifications.
func comparePointLookups(t *testing.T, ctx context.Context, q countryQuerier, cols osmBoundaryColumns, points []testPoint) int {
	t.Helper()
	notified := 0
	cols.onStaleCountryIndex = func() { notified++ }
	mismatches := 0
	for _, p := range points {
		cols.countryIndex = false
		whole, err := countryAtPointMatches(ctx, q, cols, p.lat, p.lng)
		if err != nil {
			t.Fatalf("point %v without index: %v", p, err)
		}
		cols.countryIndex = true
		indexed, err := countryAtPointMatches(ctx, q, cols, p.lat, p.lng)
		if err != nil {
			t.Fatalf("point %v with index: %v", p, err)
		}
		if !slices.Equal(matchKeys(whole), matchKeys(indexed)) ||
			!sameCountry(pickCountry(whole), pickCountry(indexed)) {
			mismatches++
			if mismatches <= 20 {
				t.Errorf("point %v: index matches %v, whole boundaries %v", p, matchKeys(indexed), matchKeys(whole))
			}
		}
	}
	if mismatches > 0 {
		t.Fatalf("%d of %d points differ", mismatches, len(points))
	}
	return notified
}

func sameCountry(a, b *CountryBoundary) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func indexTestPoints(t *testing.T, ctx context.Context, tx pgx.Tx) []testPoint {
	t.Helper()
	vertices := queryTestPoints(t, ctx, tx, `
		SELECT DISTINCT ST_X((d).geom), ST_Y((d).geom)
		FROM (SELECT osm_id, ST_DumpPoints(geom) AS d FROM public.osm_boundaries
		      WHERE admin_level = 2 AND osm_id BETWEEN 990000001 AND 990000006) x
		-- Every eighth Roundland vertex keeps the test fast.
		WHERE osm_id <> 990000004 OR (d).path[array_length((d).path, 1)] % 8 = 0`)
	cellCorners := queryTestPoints(t, ctx, tx, `
		SELECT x, y FROM (
			SELECT DISTINCT ST_X((d).geom) AS x, ST_Y((d).geom) AS y
			FROM (SELECT ST_DumpPoints(c.geom) AS d
			      FROM public.osm_country_boundary_cells c
			      JOIN public.osm_country_boundary_sources s USING (boundary_id)
			      WHERE s.osm_id BETWEEN 990000001 AND 990000006) c
		) x
		ORDER BY md5(x::text || y::text)
		LIMIT 600`)
	if len(cellCorners) < 600 {
		t.Fatalf("only %d cell corners; the fixtures should produce a cell tree", len(cellCorners))
	}
	return slices.Concat(
		gridPoints(165.5, -48, 180.5, -33.5, 0.5), // Testland A, Enclave E, Testland B
		gridPoints(147.5, -48.5, 152.5, -43.5, 0.25),
		gridPoints(138.9, -31.2, 141.3, -28.3, 0.05),
		jitter(vertices, 1e-12), jitter(cellCorners, 1e-12),
		nearBorderPoints(),
	)
}

func TestCountryAtPointOnIndexMatchesWholeBoundaries(t *testing.T) {
	ctx, tx := countryIndexLookupTx(t)
	cols := probeColumns(t, ctx, tx)
	if !cols.countryIndex {
		t.Fatal("probe does not report the country boundary index")
	}
	points := indexTestPoints(t, ctx, tx)
	if n := comparePointLookups(t, ctx, tx, cols, points); n != 0 {
		t.Fatalf("%d lookups reported unindexed rows on a complete index", n)
	}
	t.Logf("%d points agree", len(points))

	// Sanity: points on borders belong to no country, points beside the
	// zigzag border to the side they lie on.
	cols.countryIndex = true
	for _, p := range zigzagBorder() {
		if got, err := countryAtPoint(ctx, tx, cols, p.lat, p.lng); err != nil || got != nil {
			t.Errorf("border vertex %v: got %+v, %v; want no country", p, got, err)
		}
	}
	assertCountryAt(t, ctx, tx, -30, 139.5, "Zigland", "ZA")
	assertCountryAt(t, ctx, tx, -30, 140.8, "Zagland", "ZB")
}

// The batched lookup of many points, with and without the index, matches
// the single-point lookup point by point.
func TestCountryAtPointsMatchesSinglePointLookups(t *testing.T) {
	ctx, tx := countryIndexLookupTx(t)
	cols := probeColumns(t, ctx, tx)
	points := indexTestPoints(t, ctx, tx)
	lngs := make([]float64, len(points))
	lats := make([]float64, len(points))
	for i, p := range points {
		lngs[i], lats[i] = p.lng, p.lat
	}
	const pointsSQL = `SELECT (i - 1)::text AS key, ST_SetSRID(ST_MakePoint(x, y), 4326) AS geom
		FROM unnest($1::float8[], $2::float8[]) WITH ORDINALITY AS p(x, y, i)`
	for _, indexed := range []bool{true, false} {
		cols.countryIndex = indexed
		notified := 0
		cols.onStaleCountryIndex = func() { notified++ }
		batched, err := countryAtPointsMatches(ctx, tx, cols, pointsSQL, lngs, lats)
		if err != nil {
			t.Fatalf("batched lookup (index %v): %v", indexed, err)
		}
		if notified != 0 {
			t.Fatalf("batched lookup (index %v) reported unindexed rows on a complete index", indexed)
		}
		byKey := map[string][]countryBoundaryMatch{}
		for _, m := range batched {
			byKey[m.key] = append(byKey[m.key], m)
		}
		codes, err := countryCodesAtPoints(ctx, tx, cols, pointsSQL, lngs, lats)
		if err != nil {
			t.Fatalf("batched codes (index %v): %v", indexed, err)
		}
		mismatches := 0
		for i, p := range points {
			key := strconv.Itoa(i)
			single, err := countryAtPointMatches(ctx, tx, cols, p.lat, p.lng)
			if err != nil {
				t.Fatalf("point %v: %v", p, err)
			}
			wantCode := ""
			if c := pickCountry(single); c != nil {
				wantCode = c.Code
			}
			if !slices.Equal(matchKeys(single), matchKeys(byKey[key])) || codes[key] != wantCode {
				mismatches++
				if mismatches <= 20 {
					t.Errorf("point %v (index %v): batched %v / %q, single %v / %q",
						p, indexed, matchKeys(byKey[key]), codes[key], matchKeys(single), wantCode)
				}
			}
		}
		if mismatches > 0 {
			t.Fatalf("index %v: %d of %d points differ", indexed, mismatches, len(points))
		}
	}
}

// Rows changed after the index was built are tested against the whole
// boundary, the others still through the index.
func TestCountryAtPointMixesIndexedAndChangedRows(t *testing.T) {
	ctx, tx := countryIndexLookupTx(t)
	for _, stmt := range []string{
		`UPDATE public.osm_boundaries SET name = name WHERE osm_id IN (990000001, 990000006)`,
		`UPDATE public.osm_boundaries SET country_code = 'cl' WHERE osm_id = 990000003`,
		// A row whose copy failed: exact_only without a stored box.
		`UPDATE public.osm_country_boundary_sources
		 SET exact_only = true, failed_at = now(), min_lon = NULL, min_lat = NULL, max_lon = NULL, max_lat = NULL
		 WHERE osm_id = 990000004`,
		// One country imported from a second region: same osm_id, no index row.
		`INSERT INTO public.osm_boundaries (osm_id, name, boundary_type, admin_level, country_code, source_region, geom)
		 SELECT osm_id, name, boundary_type, admin_level, 'SM', 'san-marino', geom FROM public.osm_boundaries WHERE osm_id = 990000002`,
	} {
		if _, err := tx.Exec(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	if n := countIndexedFixtures(t, ctx, tx); n != 3 {
		t.Fatalf("%d fixtures still indexed; want the 3 unchanged ones", n)
	}
	cols := probeColumns(t, ctx, tx)
	points := indexTestPoints(t, ctx, tx)
	if n := comparePointLookups(t, ctx, tx, cols, points); n == 0 {
		t.Fatal("lookups on changed rows did not ask for a refresh")
	}
	assertCountryAt(t, ctx, tx, -40, 179.5, "Testland B", "CL")
	assertCountryAt(t, ctx, tx, -41.5, 170.5, "Enclave E", "SM")
	assertCountryAt(t, ctx, tx, -45.9, 150.1, "Roundland", "AU")
}

// insertTrackActivities inserts one activity per track and returns their IDs
// in the same order.
func insertTrackActivities(t *testing.T, ctx context.Context, tx pgx.Tx, tracks []string) []string {
	t.Helper()
	ids := make([]string, len(tracks))
	for i, wkt := range tracks {
		ids[i] = insertCountryTestActivity(t, ctx, tx, wkt, nil)
	}
	return ids
}

func lineWKT(pts ...testPoint) string {
	parts := make([]string, len(pts))
	for i, p := range pts {
		parts[i] = strconv.FormatFloat(p.lng, 'g', -1, 64) + " " + strconv.FormatFloat(p.lat, 'g', -1, 64)
	}
	return "LINESTRING(" + strings.Join(parts, ", ") + ")"
}

// borderTracks returns tracks around the zigzag border: crossing it by
// various depths, ending exactly on it, running beside it on either side at
// various distances, and along it.
func borderTracks() []string {
	border := zigzagBorder()
	var tracks []string
	for i := 5; i < len(border); i += 17 {
		a, b := border[i-1], border[i]
		dx, dy := b.lng-a.lng, b.lat-a.lat
		length := math.Hypot(dx, dy)
		nx, ny := -dy/length, dx/length
		mx, my := (a.lng+b.lng)/2, (a.lat+b.lat)/2
		for _, d := range []float64{1e-12, 1e-9, 1e-6, 1e-3} {
			// Crossing the border.
			tracks = append(tracks, lineWKT(testPoint{mx - d*nx, my - d*ny}, testPoint{mx + d*nx, my + d*ny}))
			// Ending on the border from either side.
			tracks = append(tracks, lineWKT(testPoint{mx - 1e3*d*nx, my - 1e3*d*ny}, a))
			tracks = append(tracks, lineWKT(testPoint{mx + 1e3*d*nx, my + 1e3*d*ny}, b))
		}
	}
	for _, d := range []float64{-1e-3, -1e-6, -1e-9, -1e-12, 1e-12, 1e-9, 1e-6, 1e-3} {
		// Beside the border, shifted east (d > 0) or west, never crossing it.
		shifted := make([]testPoint, 0, 40)
		for _, p := range border[20:60] {
			shifted = append(shifted, testPoint{p.lng + d, p.lat})
		}
		tracks = append(tracks, lineWKT(shifted...))
	}
	tracks = append(tracks, lineWKT(border[10:50]...)) // along the border
	return tracks
}

func trackTestTracks() []string {
	return slices.Concat([]string{
		trackAcrossFixtures,
		"LINESTRING(170.2 -41.8, 170.8 -41.2)",            // inside the enclave
		"LINESTRING(170 -42, 170 -41)",                    // along the enclave border
		"LINESTRING(179.5 -50, 179.5 -47)",                // ending on Testland B's border
		"LINESTRING(178.7 -40, 178.9 -39)",                // between A and B
		"LINESTRING(148.5 -46.5, 151.5 -43.5, 149 -43.2)", // inside Roundland
		"LINESTRING(150 -45, 168 -45)",                    // Roundland into Testland A
		"LINESTRING(150 -58, 151 -58)",                    // outside every country
		"LINESTRING(147 -45.987654321, 153 -45.987654321)",
		"LINESTRING(139.5 -30, 140.8 -29)",         // Zigland into Zagland
		"LINESTRING(139.5 -30, 150.123456789 -45)", // Zigland into Roundland
		"LINESTRING(140.8 -30, 140.81 -30.01)",     // inside Zagland
		"LINESTRING(140.8 -30, 140.8 -30)",         // a single repeated point
	}, borderTracks())
}

// compareTrackLookups checks that the lookup with the index matches exactly
// the rows the lookup on the whole boundaries matches for every activity,
// and returns the number of index notifications.
func compareTrackLookups(t *testing.T, ctx context.Context, q countryQuerier, cols osmBoundaryColumns, ids, tracks []string) int {
	t.Helper()
	notified := 0
	cols.onStaleCountryIndex = func() { notified++ }
	for i, activityID := range ids {
		cols.countryIndex = false
		whole, err := trackCountryMatches(ctx, q, cols, activityID)
		if err != nil {
			t.Fatalf("track %d without index: %v", i, err)
		}
		cols.countryIndex = true
		indexed, err := trackCountryMatches(ctx, q, cols, activityID)
		if err != nil {
			t.Fatalf("track %d with index: %v", i, err)
		}
		if !slices.Equal(matchKeys(whole), matchKeys(indexed)) {
			t.Errorf("track %d %s: index matches %v, whole boundaries %v", i, tracks[i], matchKeys(indexed), matchKeys(whole))
		}
	}
	return notified
}

func TestTrackCountryCodesOnIndexMatchWholeBoundaries(t *testing.T) {
	ctx, tx := countryIndexLookupTx(t)
	cols := probeColumns(t, ctx, tx)
	tracks := trackTestTracks()
	ids := insertTrackActivities(t, ctx, tx, tracks)
	if n := compareTrackLookups(t, ctx, tx, cols, ids, tracks); n != 0 {
		t.Fatalf("%d lookups reported unindexed rows on a complete index", n)
	}
	t.Logf("%d tracks agree", len(ids))

	// The fixtures are distinguishable: a track across all yields every code.
	id := insertCountryTestActivity(t, ctx, tx, "LINESTRING(139.5 -30, 140.8 -30, 150.1 -45, 179.5 -45)", nil)
	codes, err := trackCountryCodes(ctx, tx, cols, id)
	if err != nil || !slices.Equal(codes, []string{"AU", "NZ", "PE", "ZA", "ZB"}) {
		t.Fatalf("track across all fixtures = %v, %v", codes, err)
	}

	// Changed rows: tested against the whole boundary.
	if _, err := tx.Exec(ctx, `UPDATE public.osm_boundaries SET country_code = 'cl' WHERE osm_id IN (990000003, 990000005)`); err != nil {
		t.Fatalf("update codes: %v", err)
	}
	if n := compareTrackLookups(t, ctx, tx, cols, ids, tracks); n == 0 {
		t.Fatal("lookups on changed rows did not ask for a refresh")
	}
	codes, err = trackCountryCodes(ctx, tx, cols, id)
	if err != nil || !slices.Equal(codes, []string{"AU", "CL", "NZ", "ZB"}) {
		t.Fatalf("track across all fixtures after the change = %v, %v", codes, err)
	}
}

func TestCountryLookupsWithoutIndexTables(t *testing.T) {
	ctx, tx := countryIndexLookupTx(t)
	activityID := insertCountryTestActivity(t, ctx, tx, trackAcrossFixtures, nil)
	if _, err := tx.Exec(ctx, `DROP TABLE public.osm_country_boundary_cells,
		public.osm_country_boundary_edges, public.osm_country_boundary_sources`); err != nil {
		t.Fatalf("drop index tables: %v", err)
	}
	cols := probeColumns(t, ctx, tx)
	if cols.countryIndex {
		t.Fatal("probe reports dropped index tables")
	}
	assertCountryAt(t, ctx, tx, -40, 179.5, "Testland B", "PE")
	assertCountryAt(t, ctx, tx, -45.9, 150.1, "Roundland", "AU")
	codes, err := trackCountryCodes(ctx, tx, cols, activityID)
	if err != nil || !slices.Equal(codes, []string{"NZ", "PE"}) {
		t.Fatalf("trackCountryCodes without index tables = %v, %v; want [NZ PE]", codes, err)
	}
}

// A column set probed before the index tables vanished makes the index
// query fail; inside a caller's transaction that failure must not abort the
// transaction, so the lookup answers from the whole boundaries.
func TestCountryLookupsSurviveVanishedIndexInTransaction(t *testing.T) {
	ctx, tx := countryIndexLookupTx(t)
	activityID := insertCountryTestActivity(t, ctx, tx, trackAcrossFixtures, nil)
	cols := probeColumns(t, ctx, tx)
	if _, err := tx.Exec(ctx, `DROP TABLE public.osm_country_boundary_cells,
		public.osm_country_boundary_edges, public.osm_country_boundary_sources`); err != nil {
		t.Fatalf("drop index tables: %v", err)
	}
	got, err := countryAtPoint(ctx, tx, cols, -40, 179.5)
	if err != nil || got == nil || got.Code != "PE" {
		t.Fatalf("countryAtPoint with vanished index = %+v, %v; want Testland B", got, err)
	}
	codes, err := trackCountryCodes(ctx, tx, cols, activityID)
	if err != nil || !slices.Equal(codes, []string{"NZ", "PE"}) {
		t.Fatalf("trackCountryCodes with vanished index = %v, %v; want [NZ PE]", codes, err)
	}
	if _, err := tx.Exec(ctx, `SELECT 1`); err != nil {
		t.Fatalf("transaction unusable after the failed index attempt: %v", err)
	}
}

func TestPickCountryIgnoresRowOrder(t *testing.T) {
	id := func(n int64) *int64 { return &n }
	row := func(code string) countryBoundaryRow {
		if code == "" {
			return countryBoundaryRow{}
		}
		return countryBoundaryRow{storedCode: new(code)}
	}
	matches := []countryBoundaryMatch{
		{osmID: id(7), name: new("Dupland"), row: row("")},
		{osmID: id(7), name: new("Dupland"), row: row("SM")},
		{osmID: id(7), name: new("Dupland"), row: row("AD")},
		{osmID: id(3), name: new("Codeless"), row: row("")},
		{osmID: id(9), name: new("Later"), row: row("FR")},
		{osmID: nil, name: new("Unknown"), row: row("AA")},
		{osmID: id(1), name: new(" "), row: row("ZZ")},
	}
	want := CountryBoundary{Name: "Dupland", Code: "AD"}
	for i := range len(matches) {
		rotated := slices.Concat(matches[i:], matches[:i])
		if got := pickCountry(rotated); got == nil || *got != want {
			t.Fatalf("rotation %d: pickCountry = %+v, want %+v", i, got, want)
		}
		slices.Reverse(rotated)
		if got := pickCountry(rotated); got == nil || *got != want {
			t.Fatalf("reversed rotation %d: pickCountry = %+v, want %+v", i, got, want)
		}
	}
	if got := pickCountry(matches[3:4]); got == nil || got.Name != "Codeless" {
		t.Fatalf("pickCountry(codeless only) = %+v", got)
	}
}

// The test below commits to the shared test database.

func TestCountryIndexUnindexedLookupRefreshesInBackground(t *testing.T) {
	ctx := dbaccount.AsReadOnly(dbaccount.As(t.Context(), uuid.NewString()))
	setup := testdb.Open(t)
	db := strictDB(t)
	defer db.countryIndex.close()
	commitCountryIndexFixtures(t, setup, false)

	waitIndexed := func(step string, want int) {
		t.Helper()
		db.countryIndex.wg.Wait()
		if n := countIndexedFixtures(t, t.Context(), setup); n != want {
			t.Fatalf("%s: %d fixtures indexed, want %d", step, n, want)
		}
	}
	if got, err := db.CountryAtPoint(ctx, -40, 179.5); err != nil || got == nil || got.Code != "PE" {
		t.Fatalf("CountryAtPoint = %+v, %v", got, err)
	}
	waitIndexed("lookup on unindexed rows", 6)

	// Within the retry interval a lookup on a changed row does not start
	// another refresh; a forced request does.
	if _, err := setup.Exec(t.Context(), `UPDATE public.osm_boundaries SET name = name WHERE osm_id = 990000003`); err != nil {
		t.Fatalf("update: %v", err)
	}
	if _, err := db.CountryAtPoint(ctx, -40, 179.5); err != nil {
		t.Fatalf("CountryAtPoint: %v", err)
	}
	waitIndexed("lookup within the retry interval", 5)
	db.RefreshCountryBoundaryIndexInBackground()
	waitIndexed("forced refresh", 6)

	// After close nothing starts.
	db.countryIndex.close()
	db.countryIndex.notBefore = time.Time{}
	db.RefreshCountryBoundaryIndexInBackground()
	if db.countryIndex.running {
		t.Fatal("refresh started after close")
	}
}

// A failed index row due for a retry is tested exactly and asks for a
// refresh, so the retry does not wait for an unrelated change.
func TestCountryLookupsReportFailedRowsDueForRetry(t *testing.T) {
	ctx, tx := countryIndexLookupTx(t)
	cols := probeColumns(t, ctx, tx)
	cols.countryIndex = true
	notified := 0
	cols.onStaleCountryIndex = func() { notified++ }
	for _, step := range []struct {
		name      string
		failedAgo time.Duration
		want      int
	}{
		{"recent failure", time.Hour, 0},
		{"failure due for a retry", osm.CountryBoundaryFailureRetry + time.Hour, 1},
	} {
		notified = 0
		if _, err := tx.Exec(ctx, `
			UPDATE public.osm_country_boundary_sources
			SET exact_only = true, failed_at = now() - $1::interval
			WHERE osm_id = 990000003`, step.failedAgo.String()); err != nil {
			t.Fatalf("%s: mark failed: %v", step.name, err)
		}
		got, err := countryAtPoint(ctx, tx, cols, -40, 179.5)
		if err != nil || got == nil || got.Code != "PE" {
			t.Fatalf("%s: countryAtPoint = %+v, %v; want Testland B", step.name, got, err)
		}
		if notified != step.want {
			t.Fatalf("%s: %d refresh requests, want %d", step.name, notified, step.want)
		}
	}
}

func TestConnClusterIDIsReadOncePerConnection(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	defer conn.Release()
	var want int64
	if err := conn.QueryRow(ctx, osm.CountryBoundaryClusterIDSQL).Scan(&want); err != nil {
		t.Fatalf("read system identifier: %v", err)
	}
	delete(conn.Conn().PgConn().CustomData(), countryClusterIDKey)
	if got, err := connClusterID(ctx, conn.Conn()); err != nil || got != want {
		t.Fatalf("connClusterID = %d, %v; want %d", got, err, want)
	}
	// Later calls use the value kept with the connection.
	conn.Conn().PgConn().CustomData()[countryClusterIDKey] = int64(42)
	if got, err := connClusterID(ctx, conn.Conn()); err != nil || got != 42 {
		t.Fatalf("connClusterID with a kept value = %d, %v; want 42", got, err)
	}
	delete(conn.Conn().PgConn().CustomData(), countryClusterIDKey)
}
