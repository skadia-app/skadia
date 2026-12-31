package osm

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
)

// countryIndexTestLockKey serializes the tests of the osm, database,
// handler and migrations packages that touch the country boundary index
// tables or commit country rows; their packages may run in parallel against
// one test database. Test-only key.
const countryIndexTestLockKey int64 = 0x7465737463696478

// lockCountryIndexTests holds the test lock on a dedicated connection until
// the test ends. Take it before writing anything.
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

// Synthetic country fixtures in the south Pacific, away from any real
// import. The test commits them and removes them again.
const (
	countryIndexFixtureMinID = 990100000
	countryIndexFixtureMaxID = 990100999

	// countryIndexRound has 801 vertices and oblique edges.
	countryIndexRound = `ST_Buffer(ST_SetSRID(ST_MakePoint(-150.123456789, -45.987654321), 4326), 2, 'quad_segs=200')`
	countryIndexBox   = `ST_GeomFromText('POLYGON((-146 -47, -144 -47, -144 -43, -146 -43, -146 -47))', 4326)`
	// countryIndexBowTie is self-intersecting, i.e. invalid.
	countryIndexBowTie = `ST_GeomFromText('POLYGON((-140 -47, -138 -43, -138 -47, -140 -43, -140 -47))', 4326)`
	// countryIndexMulti has two parts; the first has a hole whose ring
	// touches the shell in one point (valid).
	countryIndexMulti = `ST_GeomFromText('MULTIPOLYGON(((-136 -47, -132 -47, -132 -43, -136 -43, -136 -47),
		(-136 -45, -134 -46, -134 -44, -136 -45)), ((-131 -47, -130 -47, -130 -46, -131 -47)))', 4326)`
	// countryIndexRing129 has 2*64+1 vertices: its last edge run would
	// hold a single vertex.
	countryIndexRing129 = `ST_Buffer(ST_SetSRID(ST_MakePoint(-125.5, -45.5), 4326), 1, 'quad_segs=32')`
	// countryIndexAntimeridian spans the antimeridian in two parts, so its
	// box covers all longitudes.
	countryIndexAntimeridian = `ST_GeomFromText('MULTIPOLYGON(((179 -60, 180 -60, 180 -58, 179 -60)),
		((-180 -60, -179 -60, -180 -58, -180 -60)))', 4326)`
)

type countryIndexFixture struct {
	osmID     int64
	name      string
	region    string
	geom      string
	exactOnly bool
}

// countryIndexFixtures lists the committed fixture rows. Dupland appears
// twice, as when one country is imported from two regions.
var countryIndexFixtures = []countryIndexFixture{
	{990100001, "Roundland", "region-a", countryIndexRound, false},
	{990100002, "Boxland", "region-b", countryIndexBox, false},
	{990100003, "Bowtieland", "region-c", countryIndexBowTie, true},
	{990100004, "Multiland", "region-d", countryIndexMulti, false},
	{990100005, "Ringland", "region-e", countryIndexRing129, false},
	{990100006, "Dateland", "region-f", countryIndexAntimeridian, false},
	{990100007, "Dupland", "region-g", countryIndexBox, false},
	{990100007, "Dupland", "region-h", countryIndexBox, false},
}

// countryIndexTestPool commits the fixture rows (plus one non-country row)
// and removes them, and their index rows, when the test ends.
func countryIndexTestPool(t *testing.T) (context.Context, *pgxpool.Pool) {
	t.Helper()
	pool := testdb.Open(t)
	ctx := context.Background()
	lockCountryIndexTests(t, pool)
	removeCountryIndexFixtures(t, pool)
	t.Cleanup(func() {
		countryBoundaryTestHook = nil
		removeCountryIndexFixtures(t, pool)
	})
	for _, f := range countryIndexFixtures {
		if _, err := pool.Exec(ctx, `
			INSERT INTO public.osm_boundaries (osm_id, name, boundary_type, admin_level, source_region, geom)
			VALUES ($1, $2, 'administrative', 2, $3, `+f.geom+`)`, f.osmID, f.name, f.region); err != nil {
			t.Fatalf("insert %s: %v", f.name, err)
		}
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO public.osm_boundaries (osm_id, name, boundary_type, admin_level, source_region, geom)
		VALUES (990100099, 'Province', 'administrative', 4, 'region-a', `+countryIndexBox+`)`); err != nil {
		t.Fatalf("insert province: %v", err)
	}
	return ctx, pool
}

func removeCountryIndexFixtures(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `DELETE FROM public.osm_boundaries WHERE osm_id BETWEEN $1 AND $2`,
		countryIndexFixtureMinID, countryIndexFixtureMaxID); err != nil {
		t.Fatalf("remove fixtures: %v", err)
	}
	if _, err := RefreshCountryBoundaryIndex(ctx, pool, true); err != nil {
		t.Fatalf("refresh after removing fixtures: %v", err)
	}
}

func refreshCountryIndex(t *testing.T, ctx context.Context, pool *pgxpool.Pool) CountryBoundaryIndexStats {
	t.Helper()
	stats, err := RefreshCountryBoundaryIndex(ctx, pool, true)
	if err != nil {
		t.Fatalf("RefreshCountryBoundaryIndex: %v", err)
	}
	return stats
}

func queryInt(t *testing.T, ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := q.QueryRow(ctx, sql, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return n
}

// countryIndexRow is the current index row of one fixture row.
type countryIndexRow struct {
	boundaryID int64
	region     string
	exactOnly  bool
}

// currentCountryIndexRows maps "osm_id/region" of every fixture country row
// to its current index row; rows without one are missing.
func currentCountryIndexRows(t *testing.T, ctx context.Context, pool *pgxpool.Pool) map[string]countryIndexRow {
	t.Helper()
	rows, err := pool.Query(ctx, `
		SELECT b.osm_id::text || '/' || b.source_region, s.boundary_id, b.source_region, s.exact_only
		FROM public.osm_boundaries b
		JOIN public.osm_country_boundary_sources s ON `+CountryBoundaryIndexRowCurrentSQL+`
		WHERE b.admin_level = 2 AND b.osm_id BETWEEN $1 AND $2`, countryIndexFixtureMinID, countryIndexFixtureMaxID)
	if err != nil {
		t.Fatalf("load index rows: %v", err)
	}
	out := map[string]countryIndexRow{}
	for rows.Next() {
		var key string
		var r countryIndexRow
		if err := rows.Scan(&key, &r.boundaryID, &r.region, &r.exactOnly); err != nil {
			t.Fatalf("scan index row: %v", err)
		}
		out[key] = r
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("load index rows: %v", err)
	}
	return out
}

func fixtureKey(f countryIndexFixture) string {
	return strconv.FormatInt(f.osmID, 10) + "/" + f.region
}

func TestCountryBoundaryIndexableGeometries(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	for _, tc := range []struct {
		wkt  string
		want bool
	}{
		{"POLYGON((0 0, 1 0, 1 1, 0 0))", true},
		{"MULTIPOLYGON(((0 0, 1 0, 1 1, 0 0)), ((2 2, 3 2, 3 3, 2 2)))", true},
		{"POLYGON Z((0 0 1, 1 0 1, 1 1 1, 0 0 1))", false},
		{"POLYGON M((0 0 1, 1 0 1, 1 1 1, 0 0 1))", false},
		{"POLYGON EMPTY", false},
		{"POLYGON((0 0, 1 1, 1 0, 0 1, 0 0))", false},
		{"LINESTRING(0 0, 1 1)", false},
		{"GEOMETRYCOLLECTION(POLYGON((0 0, 1 0, 1 1, 0 0)))", false},
	} {
		var got bool
		if err := pool.QueryRow(ctx, `SELECT `+countryBoundaryIndexableSQL+` FROM (SELECT ST_GeomFromText($1, 4326) AS g) x`,
			tc.wkt).Scan(&got); err != nil {
			t.Fatalf("%s: %v", tc.wkt, err)
		}
		if got != tc.want {
			t.Errorf("indexable(%s) = %v, want %v", tc.wkt, got, tc.want)
		}
	}
}

func TestRefreshCountryBoundaryIndex_BuildsEdgesAndCells(t *testing.T) {
	ctx, pool := countryIndexTestPool(t)
	stats := refreshCountryIndex(t, ctx, pool)
	if stats.Added < len(countryIndexFixtures) {
		t.Fatalf("refresh added %d rows; want at least the %d fixture rows", stats.Added, len(countryIndexFixtures))
	}
	index := currentCountryIndexRows(t, ctx, pool)
	if len(index) != len(countryIndexFixtures) {
		t.Fatalf("index rows = %v; want one per fixture country row (none for the province)", index)
	}
	for _, f := range countryIndexFixtures {
		row, ok := index[fixtureKey(f)]
		if !ok {
			t.Fatalf("%s/%s not indexed", f.name, f.region)
		}
		if row.exactOnly != f.exactOnly {
			t.Errorf("%s: exact_only = %v, want %v", f.name, row.exactOnly, f.exactOnly)
		}
		edges := queryInt(t, ctx, pool, `SELECT count(*) FROM public.osm_country_boundary_edges WHERE boundary_id = $1`, row.boundaryID)
		cells := queryInt(t, ctx, pool, `SELECT count(*) FROM public.osm_country_boundary_cells WHERE boundary_id = $1`, row.boundaryID)
		if f.exactOnly {
			if edges+cells != 0 {
				t.Errorf("%s: exact_only row has %d edges and %d cells", f.name, edges, cells)
			}
			continue
		}
		if edges == 0 || cells == 0 {
			t.Fatalf("%s: %d edges, %d cells", f.name, edges, cells)
		}
		whole := `(SELECT b.geom FROM public.osm_boundaries b JOIN public.osm_country_boundary_sources s
			ON s.row_ctid = b.ctid WHERE s.boundary_id = $1)`
		// The edges hold exactly the segments of the boundary.
		if n := queryInt(t, ctx, pool, `
			WITH e AS (SELECT ST_AsEWKB((ST_DumpSegments(geom)).geom) g FROM public.osm_country_boundary_edges WHERE boundary_id = $1),
			     b AS (SELECT ST_AsEWKB((ST_DumpSegments(`+whole+`)).geom) g)
			SELECT (SELECT count(*) FROM (SELECT g FROM e EXCEPT ALL SELECT g FROM b) x)
			     + (SELECT count(*) FROM (SELECT g FROM b EXCEPT ALL SELECT g FROM e) y)`, row.boundaryID); n != 0 {
			t.Errorf("%s: %d segments differ between edges and boundary", f.name, n)
		}
		if n := queryInt(t, ctx, pool, `SELECT count(*) FROM public.osm_country_boundary_edges WHERE boundary_id = $1 AND ST_NPoints(geom) > $2`,
			row.boundaryID, countryBoundaryEdgeVertices+1); n != 0 {
			t.Errorf("%s: %d edges exceed %d vertices", f.name, n, countryBoundaryEdgeVertices+1)
		}
		// Inside cells lie inside, beyond the margin; boundary cells are small.
		if n := queryInt(t, ctx, pool, `
			SELECT count(*) FROM public.osm_country_boundary_cells c
			WHERE c.boundary_id = $1 AND c.inside
			  AND NOT (ST_Contains(`+whole+`, c.geom) AND NOT ST_DWithin(c.geom, ST_Boundary(`+whole+`), $2))`,
			row.boundaryID, CountryBoundaryMargin); n != 0 {
			t.Errorf("%s: %d inside cells reach the boundary", f.name, n)
		}
		if n := queryInt(t, ctx, pool, `
			SELECT count(*) FROM public.osm_country_boundary_cells
			WHERE boundary_id = $1 AND NOT inside
			  AND (ST_XMax(geom) - ST_XMin(geom) > $2 OR ST_YMax(geom) - ST_YMin(geom) > $2)`,
			row.boundaryID, countryBoundaryCellSize); n != 0 {
			t.Errorf("%s: %d boundary cells larger than the cell size", f.name, n)
		}
		// Every boundary vertex lies in a boundary cell.
		if n := queryInt(t, ctx, pool, `
			SELECT count(*) FROM (SELECT (ST_DumpPoints(`+whole+`)).geom AS p) v
			WHERE NOT EXISTS (SELECT 1 FROM public.osm_country_boundary_cells c
			                  WHERE c.boundary_id = $1 AND NOT c.inside AND ST_Intersects(c.geom, v.p))`,
			row.boundaryID); n != 0 {
			t.Errorf("%s: %d boundary vertices outside every boundary cell", f.name, n)
		}
		if f.name == "Ringland" && edges != 2 {
			t.Errorf("Ringland: %d edges, want 2 for 2*%d+1 vertices", edges, countryBoundaryEdgeVertices)
		}
	}
	if queryInt(t, ctx, pool, `
		SELECT count(*) FROM pg_class
		WHERE relname IN ('country_boundary_copy', 'country_boundary_edges_copy') AND relpersistence = 't'`) != 0 {
		t.Error("temporary copy left behind")
	}
	if stats := refreshCountryIndex(t, ctx, pool); stats.changed() {
		t.Fatalf("second refresh changed the index: %+v", stats)
	}
}

func TestRefreshCountryBoundaryIndex_RebuildsOnlyChangedRows(t *testing.T) {
	ctx, pool := countryIndexTestPool(t)
	refreshCountryIndex(t, ctx, pool)

	steps := []struct {
		name    string
		stmt    string
		changed []string // keys whose index row must be replaced
		gone    []string // keys that no longer exist
	}{
		{name: "non-country row updated", stmt: `UPDATE public.osm_boundaries SET name = 'Province 2' WHERE osm_id = 990100099`},
		{name: "country renamed", stmt: `UPDATE public.osm_boundaries SET name = 'Roundland 2' WHERE osm_id = 990100001`,
			changed: []string{"990100001/region-a"}},
		{name: "country rewritten unchanged", stmt: `UPDATE public.osm_boundaries SET geom = geom WHERE osm_id = 990100002`,
			changed: []string{"990100002/region-b"}},
		{name: "one of two duplicate rows changed", stmt: `UPDATE public.osm_boundaries SET name = 'Dupland 2' WHERE osm_id = 990100007 AND source_region = 'region-h'`,
			changed: []string{"990100007/region-h"}},
		{name: "country deleted", stmt: `DELETE FROM public.osm_boundaries WHERE osm_id = 990100004`,
			gone: []string{"990100004/region-d"}},
		{name: "row promoted to a country", stmt: `UPDATE public.osm_boundaries SET admin_level = 2, source_region = 'region-p' WHERE osm_id = 990100099`,
			changed: []string{"990100099/region-p"}},
	}
	for _, step := range steps {
		before := currentCountryIndexRows(t, ctx, pool)
		if _, err := pool.Exec(ctx, step.stmt); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		refreshCountryIndex(t, ctx, pool)
		after := currentCountryIndexRows(t, ctx, pool)
		changed := map[string]bool{}
		for _, k := range step.changed {
			changed[k] = true
		}
		gone := map[string]bool{}
		for _, k := range step.gone {
			gone[k] = true
		}
		for k, row := range before {
			switch {
			case gone[k]:
				if _, ok := after[k]; ok {
					t.Errorf("%s: %s still indexed", step.name, k)
				}
			case changed[k]:
				if a, ok := after[k]; !ok || a.boundaryID == row.boundaryID {
					t.Errorf("%s: %s not rebuilt (%v)", step.name, k, ok)
				}
			default:
				if a, ok := after[k]; !ok || a.boundaryID != row.boundaryID {
					t.Errorf("%s: unchanged %s rebuilt or lost", step.name, k)
				}
			}
		}
		for _, k := range step.changed {
			if _, ok := after[k]; !ok {
				t.Errorf("%s: %s not indexed", step.name, k)
			}
		}
		if n := queryInt(t, ctx, pool, `
			SELECT count(*) FROM public.osm_country_boundary_sources s
			WHERE NOT EXISTS (SELECT 1 FROM public.osm_boundaries b WHERE `+CountryBoundaryIndexRowCurrentSQL+`)`); n != 0 {
			t.Errorf("%s: %d index rows of vanished row versions kept", step.name, n)
		}
	}
}

// A row location freed by VACUUM can be reused by a new row; its index row
// must not be taken for the new row.
func TestRefreshCountryBoundaryIndex_ReusedRowLocation(t *testing.T) {
	ctx, pool := countryIndexTestPool(t)
	refreshCountryIndex(t, ctx, pool)
	var oldCtid string
	if err := pool.QueryRow(ctx, `SELECT ctid::text FROM public.osm_boundaries WHERE osm_id = 990100002`).Scan(&oldCtid); err != nil {
		t.Fatalf("load ctid: %v", err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM public.osm_boundaries WHERE osm_id = 990100002`); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, err := pool.Exec(ctx, `VACUUM public.osm_boundaries`); err != nil {
		t.Fatalf("vacuum: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO public.osm_boundaries (osm_id, name, boundary_type, admin_level, source_region, geom)
		VALUES (990100002, 'Boxland', 'administrative', 2, 'region-b', `+countryIndexRound+`)`); err != nil {
		t.Fatalf("reinsert: %v", err)
	}
	var newCtid string
	if err := pool.QueryRow(ctx, `SELECT ctid::text FROM public.osm_boundaries WHERE osm_id = 990100002`).Scan(&newCtid); err != nil {
		t.Fatalf("load ctid: %v", err)
	}
	t.Logf("row location %s, reused: %v", newCtid, newCtid == oldCtid)
	if n := queryInt(t, ctx, pool, `
		SELECT count(*) FROM public.osm_boundaries b
		JOIN public.osm_country_boundary_sources s ON `+CountryBoundaryIndexRowCurrentSQL+`
		WHERE b.osm_id = 990100002`); n != 0 {
		t.Fatal("the new row matched an index row before any refresh")
	}
	refreshCountryIndex(t, ctx, pool)
	if _, ok := currentCountryIndexRows(t, ctx, pool)["990100002/region-b"]; !ok {
		t.Fatal("reinserted row not indexed")
	}
}

// failCountryBoundaryStep makes the given step of the row osmID fail with a
// server error, as a damaged value or a failing statement would.
func failCountryBoundaryStep(step string, osmID int64, sql string) {
	countryBoundaryTestHook = func(ctx context.Context, s string, tx pgx.Tx, id *int64) error {
		if s != step || id == nil || *id != osmID {
			return nil
		}
		_, err := tx.Exec(ctx, sql)
		return err
	}
}

type countryIndexFailure struct {
	exactOnly bool
	failed    bool
	lastError string
	hasBox    bool
	parts     int
}

func loadCountryIndexFailure(t *testing.T, ctx context.Context, pool *pgxpool.Pool, boundaryID int64) countryIndexFailure {
	t.Helper()
	var f countryIndexFailure
	var lastError *string
	if err := pool.QueryRow(ctx, `
		SELECT exact_only, failed_at IS NOT NULL, last_error, min_lon IS NOT NULL,
		       (SELECT count(*) FROM public.osm_country_boundary_edges WHERE boundary_id = $1)::int
		     + (SELECT count(*) FROM public.osm_country_boundary_cells WHERE boundary_id = $1)::int
		FROM public.osm_country_boundary_sources WHERE boundary_id = $1`, boundaryID,
	).Scan(&f.exactOnly, &f.failed, &lastError, &f.hasBox, &f.parts); err != nil {
		t.Fatalf("load index row: %v", err)
	}
	if lastError != nil {
		f.lastError = *lastError
	}
	return f
}

func TestRefreshCountryBoundaryIndex_KeepsFailingRowExact(t *testing.T) {
	ctx, pool := countryIndexTestPool(t)
	failCountryBoundaryStep("build", 990100002, `SELECT 1 / 0`)
	stats := refreshCountryIndex(t, ctx, pool)
	index := currentCountryIndexRows(t, ctx, pool)
	if stats.Failed != 1 || len(index) != len(countryIndexFixtures) {
		t.Fatalf("refresh %+v indexed %d rows; want one failure and every row indexed", stats, len(index))
	}
	box, round := index["990100002/region-b"], index["990100001/region-a"]
	f := loadCountryIndexFailure(t, ctx, pool, box.boundaryID)
	if !f.exactOnly || !f.failed || !strings.Contains(f.lastError, "division by zero") || f.parts != 0 || !f.hasBox {
		t.Fatalf("failed row = %+v; want exact_only with failure, box and no edges or cells", f)
	}
	if round.exactOnly {
		t.Fatal("Roundland left to the exact test")
	}
	// The failure is not retried until the row changes or the retry time
	// has passed.
	countryBoundaryTestHook = nil
	if stats := refreshCountryIndex(t, ctx, pool); stats.changed() {
		t.Fatalf("refresh retried a failed row early: %+v", stats)
	}
	if _, err := pool.Exec(ctx, `UPDATE public.osm_country_boundary_sources SET failed_at = now() - $1::interval
		WHERE boundary_id = $2`, (CountryBoundaryFailureRetry + time.Hour).String(), box.boundaryID); err != nil {
		t.Fatalf("age failure: %v", err)
	}
	if stats := refreshCountryIndex(t, ctx, pool); stats.Removed != 1 || stats.Added != 1 || stats.Failed != 0 {
		t.Fatalf("retry after the retry time = %+v; want the row rebuilt", stats)
	}
	if row := currentCountryIndexRows(t, ctx, pool)["990100002/region-b"]; row.exactOnly {
		t.Fatal("retried row still exact_only")
	}
}

func TestRefreshCountryBoundaryIndex_RowOverBudgetDoesNotBlockOthers(t *testing.T) {
	ctx, pool := countryIndexTestPool(t)
	defer func(b time.Duration) { countryBoundaryRowBudget = b }(countryBoundaryRowBudget)
	countryBoundaryRowBudget = time.Second
	// Roundland is the largest fixture; make it hang in its build.
	failCountryBoundaryStep("build", 990100001, `SELECT pg_sleep(30)`)
	start := time.Now()
	stats := refreshCountryIndex(t, ctx, pool)
	if elapsed := time.Since(start); elapsed > 20*time.Second {
		t.Fatalf("refresh took %s; the row budget did not stop the hanging row", elapsed)
	}
	index := currentCountryIndexRows(t, ctx, pool)
	if stats.Failed != 1 || len(index) != len(countryIndexFixtures) {
		t.Fatalf("refresh %+v indexed %d rows; want the hanging row failed and every row indexed", stats, len(index))
	}
	f := loadCountryIndexFailure(t, ctx, pool, index["990100001/region-a"].boundaryID)
	if !f.exactOnly || !f.failed || !strings.Contains(f.lastError, "statement timeout") {
		t.Fatalf("hanging row = %+v; want exact_only after a statement timeout", f)
	}
	for k, row := range index {
		if k != "990100001/region-a" && k != "990100003/region-c" && row.exactOnly {
			t.Errorf("%s left to the exact test", k)
		}
	}
}

func TestRefreshCountryBoundaryIndex_CopyFailureSkipsRow(t *testing.T) {
	ctx, pool := countryIndexTestPool(t)
	failCountryBoundaryStep("copy", 990100004, `SELECT 1 / 0`)
	stats := refreshCountryIndex(t, ctx, pool)
	index := currentCountryIndexRows(t, ctx, pool)
	if stats.Failed != 1 || len(index) != len(countryIndexFixtures) {
		t.Fatalf("refresh %+v indexed %d rows; want one failure and every row indexed", stats, len(index))
	}
	f := loadCountryIndexFailure(t, ctx, pool, index["990100004/region-d"].boundaryID)
	if !f.exactOnly || !f.failed || f.hasBox || f.parts != 0 {
		t.Fatalf("row whose copy failed = %+v; want exact_only without box, edges or cells", f)
	}
}

func TestRefreshCountryBoundaryIndex_ResourceErrorStopsRefresh(t *testing.T) {
	ctx, pool := countryIndexTestPool(t)
	failCountryBoundaryStep("build", 990100002, `DO $$ BEGIN RAISE EXCEPTION 'synthetic' USING ERRCODE = 'disk_full'; END $$`)
	if _, err := RefreshCountryBoundaryIndex(ctx, pool, true); err == nil {
		t.Fatal("refresh went on after a disk-full error")
	}
	if _, ok := currentCountryIndexRows(t, ctx, pool)["990100002/region-b"]; ok {
		t.Fatal("row stored although its build hit a resource error")
	}
}

func TestCountryIndexReusesCleanSession(t *testing.T) {
	countryIndexTestPool(t)
	pool, _ := strict.Open(t)
	ctx := dbaccount.System(t.Context(), dbaccount.Maps)
	check := func() int {
		t.Helper()
		var pid int
		if err := pool.QueryRow(ctx, `SELECT pg_backend_pid()
 WHERE to_regclass('pg_temp.country_boundary_copy') IS NULL
 AND to_regclass('pg_temp.country_boundary_edges_copy') IS NULL`).Scan(&pid); err != nil {
			t.Fatal(err)
		}
		return pid
	}
	pid := check()
	failCountryBoundaryStep("build", 990100002, `DO $$ BEGIN RAISE EXCEPTION 'synthetic' USING ERRCODE = 'disk_full'; END $$`)
	if _, err := RefreshCountryBoundaryIndex(ctx, pool, true); err == nil || !strings.Contains(err.Error(), "synthetic") {
		t.Fatal(err)
	}
	if check() != pid {
		t.Fatal("session changed after failure")
	}
	countryBoundaryTestHook = nil
	if stats := refreshCountryIndex(t, ctx, pool); stats.Added == 0 || check() != pid {
		t.Fatal("expected a successful retry on the same connection")
	}
}

// A refresh leaves fresh planner statistics of its three tables, also when
// the session has only the rights of the map work, which owns none of them.
func TestRefreshCountryBoundaryIndex_RefreshesStatistics(t *testing.T) {
	for _, mode := range []dbaccount.Mode{dbaccount.Off, dbaccount.Strict} {
		t.Run([]string{"off", "report", "strict"}[mode], func(t *testing.T) {
			_, owner := countryIndexTestPool(t)
			pool, _ := strict.OpenProbe(t, mode, nil)
			ctx := dbaccount.System(t.Context(), dbaccount.Maps)
			var before time.Time
			if err := owner.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&before); err != nil {
				t.Fatal(err)
			}
			if stats := refreshCountryIndex(t, ctx, pool); stats.Added == 0 {
				t.Fatal("the refresh added no row")
			}
			for _, table := range []string{"sources", "edges", "cells"} {
				// Automatic runs have a time of their own.
				var analyzed *time.Time
				var planned, rows int
				if err := owner.QueryRow(ctx, `SELECT pg_stat_get_last_analyze_time(oid), reltuples::int,
					(SELECT count(*) FROM public.osm_country_boundary_`+table+`) FROM pg_class
					WHERE oid='public.osm_country_boundary_`+table+`'::regclass`).Scan(&analyzed, &planned, &rows); err != nil {
					t.Fatal(err)
				}
				if analyzed == nil || analyzed.Before(before) || rows == 0 || planned != rows {
					t.Errorf("%s: analyzed %v, refresh from %v; planned with %d of %d rows", table, analyzed, before, planned, rows)
				}
			}
		})
	}
}

func TestRefreshCountryBoundaryIndex_InterruptedRefreshKeepsFinishedRows(t *testing.T) {
	ctx, pool := countryIndexTestPool(t)
	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	builds := 0
	countryBoundaryTestHook = func(_ context.Context, step string, _ pgx.Tx, _ *int64) error {
		if step == "build" {
			builds++
			if builds == 3 {
				cancel()
				return context.Canceled
			}
		}
		return nil
	}
	if _, err := RefreshCountryBoundaryIndex(cctx, pool, true); !errors.Is(err, context.Canceled) {
		t.Fatalf("interrupted refresh = %v; want context.Canceled", err)
	}
	countryBoundaryTestHook = nil
	kept := currentCountryIndexRows(t, ctx, pool)
	if len(kept) < 2 || len(kept) >= len(countryIndexFixtures) {
		t.Fatalf("%d rows indexed before the interruption; want the finished ones", len(kept))
	}
	stats := refreshCountryIndex(t, ctx, pool)
	after := currentCountryIndexRows(t, ctx, pool)
	if len(after) != len(countryIndexFixtures) || stats.Added != len(countryIndexFixtures)-len(kept) {
		t.Fatalf("resumed refresh added %d, indexed %d; want the remaining %d of %d",
			stats.Added, len(after), len(countryIndexFixtures)-len(kept), len(countryIndexFixtures))
	}
	for k, row := range kept {
		if after[k].boundaryID != row.boundaryID {
			t.Errorf("%s rebuilt by the resumed refresh", k)
		}
	}
}

// Rewrites move rows and keep their xmin. Two rows of one country (same
// osm_id, imported from two regions) written by one transaction can then
// trade locations; their index rows must not be taken for each other.
//
// CLUSTER produces the trade deterministically: on a fresh data file the
// two rows are the only tuples, and CLUSTER rewrites them in index order.
// VACUUM FULL produces it only by dropping a dead tuple ahead of them, and
// whether it may drop one depends on transactions running anywhere in the
// cluster; its subtest therefore checks the rewrite itself, which changes
// the data file just the same.
func TestRefreshCountryBoundaryIndex_RewriteMovesRowsWithSameXmin(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	lockCountryIndexTests(t, pool)
	removeCountryIndexFixtures(t, pool)
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DROP INDEX IF EXISTS public.country_index_test_cluster`)
		removeCountryIndexFixtures(t, pool)
	})

	if n := queryInt(t, ctx, pool, `SELECT count(*) FROM public.osm_boundaries`); n != 0 {
		t.Fatalf("osm_boundaries holds %d rows; this test needs it to itself", n)
	}
	// One transaction: a fresh data file holding only the two rows, region-a
	// first, both with the same xmin.
	if _, err := pool.Exec(ctx, `
		BEGIN;
		TRUNCATE public.osm_boundaries;
		INSERT INTO public.osm_boundaries (osm_id, name, boundary_type, admin_level, source_region, geom)
		VALUES (990100051, 'Twinland', 'administrative', 2, 'region-a', `+countryIndexBox+`);
		INSERT INTO public.osm_boundaries (osm_id, name, boundary_type, admin_level, source_region, geom)
		VALUES (990100051, 'Twinland', 'administrative', 2, 'region-b', `+countryIndexRound+`);
		COMMIT`); err != nil {
		t.Fatalf("insert rows: %v", err)
	}
	refreshCountryIndex(t, ctx, pool)

	location := func(region string) (ctid string, xmin int64) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT ctid::text, xmin::text::bigint FROM public.osm_boundaries
			WHERE osm_id = 990100051 AND source_region = $1`, region).Scan(&ctid, &xmin); err != nil {
			t.Fatalf("load location: %v", err)
		}
		return ctid, xmin
	}
	// check counts the rows with a current index row and fails when one of
	// them matched the index row of another geometry (its stored box differs
	// from the row's own).
	check := func(step string, wantCurrent int) {
		t.Helper()
		current := queryInt(t, ctx, pool, `
			SELECT count(*) FROM public.osm_boundaries b
			JOIN public.osm_country_boundary_sources s ON `+CountryBoundaryIndexRowCurrentSQL+`
			WHERE b.osm_id = 990100051`)
		if current != wantCurrent {
			t.Fatalf("%s: %d rows with a current index row, want %d", step, current, wantCurrent)
		}
		if n := queryInt(t, ctx, pool, `
			SELECT count(*) FROM public.osm_boundaries b
			JOIN public.osm_country_boundary_sources s ON `+CountryBoundaryIndexRowCurrentSQL+`
			WHERE b.osm_id = 990100051
			  AND (s.min_lon, s.min_lat, s.max_lon, s.max_lat)
			      IS DISTINCT FROM (ST_XMin(Box2D(b.geom)), ST_YMin(Box2D(b.geom)), ST_XMax(Box2D(b.geom)), ST_YMax(Box2D(b.geom)))`); n != 0 {
			t.Fatalf("%s: %d rows matched the index row of another geometry", step, n)
		}
	}
	check("after the refresh", 2)

	t.Run("cluster trades the rows", func(t *testing.T) {
		oldA, xminA := location("region-a")
		if _, err := pool.Exec(ctx, `CREATE INDEX country_index_test_cluster ON public.osm_boundaries (source_region DESC)`); err != nil {
			t.Fatalf("create index: %v", err)
		}
		if _, err := pool.Exec(ctx, `CLUSTER public.osm_boundaries USING country_index_test_cluster`); err != nil {
			t.Fatalf("cluster: %v", err)
		}
		if _, err := pool.Exec(ctx, `DROP INDEX public.country_index_test_cluster`); err != nil {
			t.Fatalf("drop index: %v", err)
		}
		newB, xminB := location("region-b")
		if newB != oldA || xminB != xminA {
			t.Fatalf("region-b row at %s (xmin %d), region-a was at %s (xmin %d); want the trade the test is about",
				newB, xminB, oldA, xminA)
		}
		// Location, xmin and osm_id alone take region-a's index row for
		// region-b's row.
		if n := queryInt(t, ctx, pool, `
			SELECT count(*) FROM public.osm_boundaries b
			JOIN public.osm_country_boundary_sources s
			  ON s.row_ctid = b.ctid AND s.row_xmin = b.xmin::text::bigint AND s.osm_id = b.osm_id
			WHERE b.osm_id = 990100051 AND b.source_region = 'region-b'`); n != 1 {
			t.Fatalf("precondition: %d stale matches on location and xmin, want 1", n)
		}
		check("after CLUSTER", 0)
		refreshCountryIndex(t, ctx, pool)
		check("after the refresh", 2)
	})

	t.Run("vacuum full", func(t *testing.T) {
		if _, err := pool.Exec(ctx, `VACUUM FULL public.osm_boundaries`); err != nil {
			t.Fatalf("vacuum full: %v", err)
		}
		check("after VACUUM FULL", 0)
		refreshCountryIndex(t, ctx, pool)
		check("after the refresh", 2)
	})

	t.Run("reload in one transaction", func(t *testing.T) {
		if _, err := pool.Exec(ctx, `
			BEGIN;
			CREATE TEMP TABLE country_index_reload ON COMMIT DROP AS
				SELECT * FROM public.osm_boundaries ORDER BY source_region DESC;
			TRUNCATE public.osm_boundaries;
			INSERT INTO public.osm_boundaries SELECT * FROM country_index_reload;
			COMMIT`); err != nil {
			t.Fatalf("reload: %v", err)
		}
		check("after the reload", 0)
		refreshCountryIndex(t, ctx, pool)
		check("after the refresh", 2)
	})
}

func TestRefreshCountryBoundaryIndex_ConcurrentProcessesBuildOnce(t *testing.T) {
	ctx, pool := countryIndexTestPool(t)
	pools := []*pgxpool.Pool{pool, testdb.OpenOwn(t), testdb.OpenOwn(t)}

	var wg sync.WaitGroup
	stats := make([]CountryBoundaryIndexStats, len(pools))
	errs := make([]error, len(pools))
	for i, p := range pools {
		wg.Go(func() { stats[i], errs[i] = RefreshCountryBoundaryIndex(ctx, p, true) })
	}
	wg.Wait()
	builders := 0
	for i := range pools {
		if errs[i] != nil {
			t.Fatalf("refresh %d: %v", i, errs[i])
		}
		if stats[i].Added > 0 {
			builders++
		}
	}
	if builders != 1 || len(currentCountryIndexRows(t, ctx, pool)) != len(countryIndexFixtures) {
		t.Fatalf("%d of %d waiting refreshes built rows; want exactly one building all", builders, len(pools))
	}
}

func TestRefreshCountryBoundaryIndex_SkipsWithoutWait(t *testing.T) {
	ctx, pool := countryIndexTestPool(t)

	t.Run("while another build runs", func(t *testing.T) {
		holder, err := pool.Acquire(ctx)
		if err != nil {
			t.Fatalf("acquire: %v", err)
		}
		defer holder.Release()
		if _, err := holder.Exec(ctx, `SELECT pg_advisory_lock($1)`, CountryBoundaryIndexLockKey); err != nil {
			t.Fatalf("hold lock: %v", err)
		}
		defer func() {
			if _, err := holder.Exec(context.Background(), `SELECT pg_advisory_unlock($1)`, CountryBoundaryIndexLockKey); err != nil {
				t.Errorf("release advisory lock: %v", err)
			}
			// The session of the cancelled refresh may still get the lock until
			// its cancellation has reached the server.
			testdb.WaitAdvisoryLockFree(t, pool, CountryBoundaryIndexLockKey)
		}()

		start := time.Now()
		if stats, err := RefreshCountryBoundaryIndex(ctx, pool, false); err != nil || !stats.Skipped || stats.changed() {
			t.Fatalf("refresh without wait while locked = %+v, %v; want skipped", stats, err)
		}
		if elapsed := time.Since(start); elapsed > 5*time.Second {
			t.Fatalf("refresh without wait blocked for %s", elapsed)
		}
		// With wait it blocks until the lock is released.
		waitCtx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
		defer cancel()
		if _, err := RefreshCountryBoundaryIndex(waitCtx, pool, true); err == nil {
			t.Fatal("refresh with wait returned while another build held the lock")
		}
	})

	t.Run("while a region import runs", func(t *testing.T) {
		const region = "country-index-test-region"
		if _, err := pool.Exec(ctx, `
			INSERT INTO public.osm_import_regions (region_id, label, continent, categories, status)
			VALUES ($1, 'Test', 'test', '{}', 'importing')`, region); err != nil {
			t.Fatalf("insert region: %v", err)
		}
		defer func() {
			if _, err := pool.Exec(context.Background(), `DELETE FROM public.osm_import_regions WHERE region_id = $1`, region); err != nil {
				t.Errorf("delete test region: %v", err)
			}
		}()
		holder, err := pool.Acquire(ctx)
		if err != nil {
			t.Fatalf("acquire: %v", err)
		}
		defer holder.Release()
		defer holder.Exec(context.Background(), `SELECT pg_advisory_unlock_all()`) //nolint:errcheck
		if _, err := holder.Exec(ctx, `SELECT pg_advisory_lock($1)`, regionImportLockKey(region)); err != nil {
			t.Fatalf("hold region lock: %v", err)
		}
		if stats, err := RefreshCountryBoundaryIndex(ctx, pool, false); err != nil || !stats.Skipped || stats.changed() {
			t.Fatalf("refresh without wait during import = %+v, %v; want skipped", stats, err)
		}
		if _, err := holder.Exec(ctx, `SELECT pg_advisory_unlock($1)`, regionImportLockKey(region)); err != nil {
			t.Fatalf("release region lock: %v", err)
		}
		// A leftover 'importing' status without a held lock does not block.
		if stats, err := RefreshCountryBoundaryIndex(ctx, pool, false); err != nil || stats.Skipped || stats.Added == 0 {
			t.Fatalf("refresh without wait after import = %+v, %v; want built", stats, err)
		}
	})
}

func TestRefreshCountryBoundaryIndexForRegion_BuildsOnlyThatRegion(t *testing.T) {
	ctx, pool := countryIndexTestPool(t)
	stats, err := RefreshCountryBoundaryIndexForRegion(ctx, pool, "region-b")
	if err != nil {
		t.Fatalf("refresh for region: %v", err)
	}
	index := currentCountryIndexRows(t, ctx, pool)
	if _, ok := index["990100002/region-b"]; !ok || len(index) != 1 || stats.Added != 1 {
		t.Fatalf("refresh for region-b = %+v, indexed %v; want only Boxland", stats, index)
	}
	refreshCountryIndex(t, ctx, pool)
	if n := len(currentCountryIndexRows(t, ctx, pool)); n != len(countryIndexFixtures) {
		t.Fatalf("full refresh indexed %d rows, want %d", n, len(countryIndexFixtures))
	}
}

func TestRefreshCountryBoundaryIndex_StoreFailureSkipsRow(t *testing.T) {
	ctx, pool := countryIndexTestPool(t)
	// The index row's validity test reads the whole geometry; a failure
	// there fails only the row.
	failCountryBoundaryStep("store", 990100002, `SELECT 1 / 0`)
	stats := refreshCountryIndex(t, ctx, pool)
	index := currentCountryIndexRows(t, ctx, pool)
	if stats.Failed != 1 || len(index) != len(countryIndexFixtures) {
		t.Fatalf("refresh %+v indexed %d rows; want one failure and every row indexed", stats, len(index))
	}
	f := loadCountryIndexFailure(t, ctx, pool, index["990100002/region-b"].boundaryID)
	if !f.exactOnly || !f.failed || f.hasBox || f.parts != 0 {
		t.Fatalf("row whose store failed = %+v; want exact_only without box, edges or cells", f)
	}
}
