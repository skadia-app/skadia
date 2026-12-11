package database

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/osm"
)

func strPtr(s string) *string { return &s }

// Catalog boxes (osm/regions.go) and boundary boxes as observed on an import.
var (
	italyMainBox     = bbox{6.6272658, 35.2889616, 18.7844746, 47.0921485}
	sanMarinoBox     = bbox{12.402433, 43.893632, 12.5169591, 43.992042}
	liechtensteinBox = bbox{9.4715658, 47.0484291, 9.6357143, 47.270581}
)

func TestIsRegionMainCountry(t *testing.T) {
	tests := []struct {
		name   string
		region string
		box    bbox
		want   bool
	}{
		{"main country", "italy", italyMainBox, true},
		{"region id is normalized", " Italy ", italyMainBox, true},
		{"enclave inside the region", "italy", sanMarinoBox, false},
		{"small country region", "liechtenstein", liechtensteinBox, true},
		{"box outside the region", "liechtenstein", sanMarinoBox, false},
		{"region outside the catalog", "united-kingdom", italyMainBox, false},
		{"empty box", "italy", bbox{}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := isRegionMainCountry(tc.region, tc.box); got != tc.want {
				t.Fatalf("isRegionMainCountry(%q) = %v, want %v", tc.region, got, tc.want)
			}
		})
	}
}

func TestCountryBoundaryRowCode(t *testing.T) {
	tests := []struct {
		name string
		row  countryBoundaryRow
		want string
	}{
		{"stored code wins", countryBoundaryRow{strPtr("pe"), strPtr("italy"), italyMainBox}, "PE"},
		{"stored code without region", countryBoundaryRow{strPtr(" DE "), nil, bbox{}}, "DE"},
		{"invalid stored code falls back to region", countryBoundaryRow{strPtr("ITA"), strPtr("italy"), italyMainBox}, "IT"},
		{"empty stored code falls back to region", countryBoundaryRow{strPtr(""), strPtr("italy"), italyMainBox}, "IT"},
		{"enclave does not inherit the region code", countryBoundaryRow{nil, strPtr("italy"), sanMarinoBox}, ""},
		{"multi-country region", countryBoundaryRow{nil, strPtr("europe"), italyMainBox}, ""},
		{"no data", countryBoundaryRow{}, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.row.code(); got != tc.want {
				t.Fatalf("code() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestCountryBoundaryCodeSelectOmitsMissingColumns(t *testing.T) {
	sel := countryBoundaryCodeSelect(osmBoundaryColumns{table: true})
	if strings.Contains(sel, "country_code") || strings.Contains(sel, "source_region") {
		t.Fatalf("select references a missing column: %s", sel)
	}
	sel = countryBoundaryCodeSelect(osmBoundaryColumns{table: true, sourceRegion: true})
	if strings.Contains(sel, "country_code") {
		t.Fatalf("select references missing country_code: %s", sel)
	}
	sel = countryBoundaryCodeSelect(osmBoundaryColumns{table: true, countryCode: true})
	if strings.Contains(sel, "source_region") {
		t.Fatalf("select references missing source_region: %s", sel)
	}
}

// multiCountryImportRegions are catalog regions that span several countries
// and therefore must not map to a single code.
var multiCountryImportRegions = map[string]bool{
	"europe":               true,
	"central-asia":         true,
	"southeast-asia":       true,
	"israel-and-palestine": true,
	"gcc-states":           true,
	"central-america":      true,
	"east-africa":          true,
	"north-africa":         true,
}

func TestRegionToISOCoversSingleCountryImportRegions(t *testing.T) {
	for _, r := range osm.Regions {
		code, mapped := regionToISO[r.ID]
		if _, single := osm.RegionISO(r.ID); !single && !mapped {
			// No single country in the catalogue and no hand-written code:
			// collections, continents and multi-country entries.
			continue
		}
		if multiCountryImportRegions[r.ID] {
			if mapped {
				t.Errorf("multi-country region %q must not map to %q", r.ID, code)
			}
			continue
		}
		if !mapped {
			t.Errorf("import region %q has no ISO country code", r.ID)
			continue
		}
		if normalizeCountryCode(code) != code {
			t.Errorf("region %q maps to invalid code %q", r.ID, code)
		}
	}
}

// Synthetic country boundaries around the new-zealand catalog box
// (166.43,-47.29 – 178.58,-34.39):
//   - "Testland A" (no stored code) spans the region box, with a hole for
//   - "Enclave E" (no stored code), and
//   - "Testland B" (stored code "pe") east of A.
//
// All rows belong to region new-zealand. Region fallback: A covers the region
// box → NZ; E and B cover a negligible share → no region code. B's stored
// code → PE.
const (
	testlandA = "POLYGON((166.43 -47.29, 178.58 -47.29, 178.58 -34.39, 166.43 -34.39, 166.43 -47.29), (170 -42, 171 -42, 171 -41, 170 -41, 170 -42))"
	enclaveE  = "POLYGON((170 -42, 171 -42, 171 -41, 170 -41, 170 -42))"
	testlandB = "POLYGON((179 -47, 180 -47, 180 -34, 179 -34, 179 -47))"
)

// countryBoundaryTestTx opens a rolled-back transaction holding the synthetic
// country boundaries. Country rows of the fixture regions are removed inside
// the transaction so only the fixtures are visible there.
func countryBoundaryTestTx(t *testing.T) (context.Context, pgx.Tx) {
	t.Helper()
	pool := testdb.Open(t)
	ctx := context.Background()
	lockCountryIndexTests(t, pool)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })

	// Take every lock the tests need up front: upgrading a lock later
	// (ALTER, DROP) can deadlock with tests of other packages.
	if _, err := tx.Exec(ctx, `LOCK TABLE public.osm_boundaries, public.osm_country_boundary_sources, public.osm_country_boundary_edges,
		public.osm_country_boundary_cells IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatalf("lock boundary tables: %v", err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM public.osm_boundaries WHERE admin_level = 2 AND source_region IN ('new-zealand', 'san-marino')`); err != nil {
		t.Fatalf("clear fixture regions: %v", err)
	}
	for _, row := range []struct {
		osmID int64
		name  string
		code  *string
		wkt   string
	}{
		{990000001, "Testland A", nil, testlandA},
		{990000002, "Enclave E", nil, enclaveE},
		{990000003, "Testland B", strPtr("pe"), testlandB},
	} {
		if _, err := tx.Exec(ctx, `
			INSERT INTO public.osm_boundaries (osm_id, name, boundary_type, admin_level, country_code, source_region, geom)
			VALUES ($1, $2, 'administrative', 2, $3, 'new-zealand', ST_GeomFromText($4, 4326))`,
			row.osmID, row.name, row.code, row.wkt); err != nil {
			t.Fatalf("insert boundary %s: %v", row.name, err)
		}
	}
	return ctx, tx
}

func probeColumns(t *testing.T, ctx context.Context, tx pgx.Tx) osmBoundaryColumns {
	t.Helper()
	cols, err := probeOSMBoundaryColumns(ctx, tx)
	if err != nil {
		t.Fatalf("probe columns: %v", err)
	}
	return cols
}

func assertCountryAt(t *testing.T, ctx context.Context, q countryQuerier, lat, lng float64, wantName, wantCode string) {
	t.Helper()
	cols, err := probeOSMBoundaryColumns(ctx, q)
	if err != nil {
		t.Fatalf("probe columns: %v", err)
	}
	got, err := countryAtPoint(ctx, q, cols, lat, lng)
	if err != nil {
		t.Fatalf("countryAtPoint(%v, %v): %v", lat, lng, err)
	}
	if wantName == "" {
		if got != nil {
			t.Fatalf("countryAtPoint(%v, %v) = %+v, want nil", lat, lng, *got)
		}
		return
	}
	if got == nil || got.Name != wantName || got.Code != wantCode {
		t.Fatalf("countryAtPoint(%v, %v) = %+v, want {%s %s}", lat, lng, got, wantName, wantCode)
	}
}

func TestCountryAtPointDerivesISOCode(t *testing.T) {
	ctx, tx := countryBoundaryTestTx(t)

	assertCountryAt(t, ctx, tx, -45, 168, "Testland A", "NZ")
	assertCountryAt(t, ctx, tx, -41.5, 170.5, "Enclave E", "")
	assertCountryAt(t, ctx, tx, -40, 179.5, "Testland B", "PE")
	assertCountryAt(t, ctx, tx, -58, 151, "", "")

	// The same enclave imported with its stored code wins over the codeless row.
	if _, err := tx.Exec(ctx, `
		INSERT INTO public.osm_boundaries (osm_id, name, boundary_type, admin_level, country_code, source_region, geom)
		VALUES (990000002, 'Enclave E', 'administrative', 2, 'SM', 'san-marino', ST_GeomFromText($1, 4326))`, enclaveE); err != nil {
		t.Fatalf("insert duplicate enclave: %v", err)
	}
	assertCountryAt(t, ctx, tx, -41.5, 170.5, "Enclave E", "SM")
}

func TestCountryAtPointEnclaveWithoutMainCountry(t *testing.T) {
	ctx, tx := countryBoundaryTestTx(t)
	// Main country relation missing from the import: the contained smaller
	// country must still not inherit the region code.
	if _, err := tx.Exec(ctx, `DELETE FROM public.osm_boundaries WHERE osm_id = 990000001`); err != nil {
		t.Fatalf("delete main country: %v", err)
	}
	assertCountryAt(t, ctx, tx, -41.5, 170.5, "Enclave E", "")
}

func TestCountryAtPointWithoutCountryCodeColumn(t *testing.T) {
	ctx, tx := countryBoundaryTestTx(t)
	if _, err := tx.Exec(ctx, `ALTER TABLE public.osm_boundaries DROP COLUMN country_code`); err != nil {
		t.Fatalf("drop country_code: %v", err)
	}

	assertCountryAt(t, ctx, tx, -45, 168, "Testland A", "NZ")
	// Without the stored code, B is not the region's main country.
	assertCountryAt(t, ctx, tx, -40, 179.5, "Testland B", "")

	if _, err := tx.Exec(ctx, `ALTER TABLE public.osm_boundaries DROP COLUMN source_region`); err != nil {
		t.Fatalf("drop source_region: %v", err)
	}
	assertCountryAt(t, ctx, tx, -45, 168, "Testland A", "")
}

func TestCountryAtPointWithoutBoundaryTable(t *testing.T) {
	ctx, tx := countryBoundaryTestTx(t)
	if _, err := tx.Exec(ctx, `ALTER TABLE public.osm_boundaries RENAME TO osm_boundaries_moved_for_test`); err != nil {
		t.Fatalf("rename osm_boundaries: %v", err)
	}
	assertCountryAt(t, ctx, tx, -58, 151, "", "")
}

// insertCountryTestActivity creates a user and an activity (optionally with a
// track) inside tx and returns the activity ID.
func insertCountryTestActivity(t *testing.T, ctx context.Context, tx pgx.Tx, trackWKT string, startCode *string) string {
	t.Helper()
	userID := uuid.NewString()
	activityID := uuid.NewString()
	if _, err := tx.Exec(ctx, `
		INSERT INTO users (id, username, email, email_verified, registration_source)
		VALUES ($1, $2, $3, true, 'test')`,
		userID, "country_"+userID[:8], "country_"+userID[:8]+"@example.com"); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO activities (id, user_id, sport_type, started_at, start_country_code, visited_country_codes)
		VALUES ($1, $2, 'cycling', $3, $4, '{XX}')`,
		activityID, userID, time.Now().UTC(), startCode); err != nil {
		t.Fatalf("insert activity: %v", err)
	}
	if trackWKT != "" {
		if _, err := tx.Exec(ctx, `
			INSERT INTO activity_tracks (activity_id, track_full)
			VALUES ($1, ST_GeomFromText($2, 4326))`, activityID, trackWKT); err != nil {
			t.Fatalf("insert track: %v", err)
		}
	}
	return activityID
}

func visitedCountries(t *testing.T, ctx context.Context, tx pgx.Tx, activityID string) []string {
	t.Helper()
	var got []string
	if err := tx.QueryRow(ctx, `SELECT visited_country_codes FROM activities WHERE id = $1`, activityID).Scan(&got); err != nil {
		t.Fatalf("load visited countries: %v", err)
	}
	return got
}

// trackAcrossFixtures crosses Testland A, Enclave E and Testland B.
const trackAcrossFixtures = "LINESTRING(169 -41.5, 179.5 -41.5)"

func TestRefreshVisitedCountriesFromTrackBoundaries(t *testing.T) {
	ctx, tx := countryBoundaryTestTx(t)
	activityID := insertCountryTestActivity(t, ctx, tx, trackAcrossFixtures, strPtr("ch"))

	if err := refreshActivityVisitedCountries(ctx, tx, probeColumns(t, ctx, tx), activityID); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	// CH from the start point; NZ and PE from the crossed boundaries; the
	// enclave contributes no code.
	if got, want := visitedCountries(t, ctx, tx, activityID), []string{"CH", "NZ", "PE"}; !slices.Equal(got, want) {
		t.Fatalf("visited_country_codes = %#v, want %#v", got, want)
	}
}

func TestRefreshVisitedCountriesWithoutCountryCodeColumn(t *testing.T) {
	ctx, tx := countryBoundaryTestTx(t)
	activityID := insertCountryTestActivity(t, ctx, tx, trackAcrossFixtures, nil)
	if _, err := tx.Exec(ctx, `ALTER TABLE public.osm_boundaries DROP COLUMN country_code`); err != nil {
		t.Fatalf("drop country_code: %v", err)
	}

	if err := refreshActivityVisitedCountries(ctx, tx, probeColumns(t, ctx, tx), activityID); err != nil {
		t.Fatalf("refresh without country_code column: %v", err)
	}
	if got, want := visitedCountries(t, ctx, tx, activityID), []string{"NZ"}; !slices.Equal(got, want) {
		t.Fatalf("visited_country_codes = %#v, want %#v", got, want)
	}
}

func TestRefreshVisitedCountriesWithoutTrackOrMatch(t *testing.T) {
	ctx, tx := countryBoundaryTestTx(t)

	noTrack := insertCountryTestActivity(t, ctx, tx, "", nil)
	noMatch := insertCountryTestActivity(t, ctx, tx, "LINESTRING(150 -58, 151 -58)", nil)
	cols := probeColumns(t, ctx, tx)
	for _, id := range []string{noTrack, noMatch} {
		if err := refreshActivityVisitedCountries(ctx, tx, cols, id); err != nil {
			t.Fatalf("refresh %s: %v", id, err)
		}
		if got := visitedCountries(t, ctx, tx, id); len(got) != 0 {
			t.Fatalf("visited_country_codes = %#v, want empty", got)
		}
	}
}

func TestRefreshVisitedCountriesWithoutBoundaryTable(t *testing.T) {
	ctx, tx := countryBoundaryTestTx(t)
	activityID := insertCountryTestActivity(t, ctx, tx, trackAcrossFixtures, strPtr("AT"))
	if _, err := tx.Exec(ctx, `ALTER TABLE public.osm_boundaries RENAME TO osm_boundaries_moved_for_test`); err != nil {
		t.Fatalf("rename osm_boundaries: %v", err)
	}

	if err := refreshActivityVisitedCountries(ctx, tx, probeColumns(t, ctx, tx), activityID); err != nil {
		t.Fatalf("refresh without osm_boundaries: %v", err)
	}
	if got, want := visitedCountries(t, ctx, tx, activityID), []string{"AT"}; !slices.Equal(got, want) {
		t.Fatalf("visited_country_codes = %#v, want %#v", got, want)
	}
}

func TestIsSchemaDriftError(t *testing.T) {
	for code, want := range map[string]bool{"42703": true, "42P01": true, "23505": false} {
		err := fmt.Errorf("wrapped: %w", &pgconn.PgError{Code: code})
		if got := isSchemaDriftError(err); got != want {
			t.Errorf("isSchemaDriftError(%s) = %v, want %v", code, got, want)
		}
	}
	if isSchemaDriftError(errors.New("plain")) {
		t.Error("isSchemaDriftError(plain error) = true, want false")
	}
}

func TestOSMBoundaryColumnsCacheAndDriftRetry(t *testing.T) {
	db := &DB{Pool: testdb.Open(t)}
	ctx := context.Background()

	// A fresh cached value is reused without probing.
	db.osmBoundaryCols.cols = osmBoundaryColumns{}
	db.osmBoundaryCols.probedAt = time.Now()
	if cols, err := db.osmBoundaryColumns(ctx); err != nil || cols.table {
		t.Fatalf("cached columns = %+v, %v; want cached empty set", cols, err)
	}

	// A schema-drift error invalidates the cache and retries with a fresh probe.
	var seen []osmBoundaryColumns
	got, err := withOSMBoundaryColumns(ctx, db, func(cols osmBoundaryColumns) (int, error) {
		seen = append(seen, cols)
		if len(seen) == 1 {
			return 0, &pgconn.PgError{Code: "42703"}
		}
		return 7, nil
	})
	if err != nil || got != 7 {
		t.Fatalf("withOSMBoundaryColumns = %d, %v; want 7, nil", got, err)
	}
	if len(seen) != 2 || seen[0].table || !seen[1].table {
		t.Fatalf("calls saw %+v; want stale cached set, then a fresh probe with the table", seen)
	}

	// Other errors are returned without a retry.
	calls := 0
	_, err = withOSMBoundaryColumns(ctx, db, func(osmBoundaryColumns) (int, error) {
		calls++
		return 0, errors.New("boom")
	})
	if err == nil || calls != 1 {
		t.Fatalf("non-drift error: calls=%d err=%v; want 1 call and the error", calls, err)
	}
}

func TestCountryShapeOSMID(t *testing.T) {
	for _, tc := range []struct {
		code string
		want int64
		ok   bool
	}{
		{"AA", CountryShapeOSMIDBase + 1, true},
		{"at", CountryShapeOSMIDBase + 0*26 + 19 + 1, true},
		{"ZZ", CountryShapeOSMIDBase + 26*26, true},
		{"A", 0, false},
		{"A1", 0, false},
	} {
		got, ok := CountryShapeOSMID(tc.code)
		if got != tc.want || ok != tc.ok {
			t.Errorf("CountryShapeOSMID(%q) = %d, %v; want %d, %v", tc.code, got, ok, tc.want, tc.ok)
		}
		if ok && !isCountryShape(&got) {
			t.Errorf("isCountryShape(%d) = false", got)
		}
	}
	for _, id := range []int64{1, CountryShapeOSMIDBase, CountryShapeOSMIDBase + 26*26 + 1} {
		if isCountryShape(&id) {
			t.Errorf("isCountryShape(%d) = true", id)
		}
	}
	if isCountryShape(nil) {
		t.Error("isCountryShape(nil) = true")
	}
}

// A real boundary wins over a catalogue shape, also without a code.
func TestPickCountryRealBoundaryBeatsShape(t *testing.T) {
	shapeID, _ := CountryShapeOSMID("XB")
	realID := int64(990000102)
	match := func(id int64, name string, code *string) countryBoundaryMatch {
		return countryBoundaryMatch{osmID: &id, name: &name, row: countryBoundaryRow{storedCode: code}}
	}
	got := pickCountry([]countryBoundaryMatch{
		match(shapeID, "Shape XB", strPtr("XB")),
		match(realID, "Untagged Real", nil),
	})
	if got == nil || got.Name != "Untagged Real" || got.Code != "" {
		t.Fatalf("pickCountry = %+v, want the untagged real boundary", got)
	}
	got = pickCountry([]countryBoundaryMatch{match(shapeID, "Shape XB", strPtr("XB"))})
	if got == nil || got.Code != "XB" {
		t.Fatalf("pickCountry(shape only) = %+v, want XB", got)
	}
}
