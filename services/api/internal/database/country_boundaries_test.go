package database

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/osm"
)

func strPtr(s string) *string { return &s }

func TestCountryCodeForBoundary(t *testing.T) {
	tests := []struct {
		name          string
		stored        *string
		region        *string
		regionPrimary bool
		want          string
	}{
		{"stored code wins", strPtr("pe"), strPtr("nepal"), true, "PE"},
		{"stored code without region", strPtr(" DE "), nil, false, "DE"},
		{"invalid stored code falls back to region", strPtr("DEU"), strPtr("germany"), true, "DE"},
		{"empty stored code falls back to region", strPtr(""), strPtr("italy"), true, "IT"},
		{"region fallback only for the primary boundary", nil, strPtr("italy"), false, ""},
		{"unknown region", nil, strPtr("europe"), true, ""},
		{"no data", nil, nil, true, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := countryCodeForBoundary(tc.stored, tc.region, tc.regionPrimary); got != tc.want {
				t.Fatalf("countryCodeForBoundary() = %q, want %q", got, tc.want)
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

// Synthetic country boundaries in the Southern Ocean (no real land):
//   - "Testland A" (region italy, no stored code) with a hole for
//   - "Enclave E" (region italy, no stored code), and
//   - "Testland B" (region nepal, stored code "pe").
//
// Region fallback: A is italy's largest country boundary → IT; E is not → "".
// B's stored code wins over its region → PE.
const (
	testlandA = "POLYGON((150 -60, 155 -60, 155 -50, 150 -50, 150 -60), (152 -56, 153 -56, 153 -55, 152 -55, 152 -56))"
	enclaveE  = "POLYGON((152 -56, 153 -56, 153 -55, 152 -55, 152 -56))"
	testlandB = "POLYGON((155 -60, 160 -60, 160 -50, 155 -50, 155 -60))"
)

// countryBoundaryTestTx opens a rolled-back transaction holding the synthetic
// country boundaries. Country rows of the fixture regions are removed inside
// the transaction so the region-primary rule only sees the fixtures.
func countryBoundaryTestTx(t *testing.T) (context.Context, pgx.Tx) {
	t.Helper()
	pool := testdb.Open(t)
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })

	if _, err := tx.Exec(ctx, `DELETE FROM public.osm_boundaries WHERE admin_level = 2 AND source_region IN ('italy', 'nepal', 'san-marino')`); err != nil {
		t.Fatalf("clear fixture regions: %v", err)
	}
	for _, row := range []struct {
		osmID  int64
		name   string
		code   *string
		region string
		wkt    string
	}{
		{990000001, "Testland A", nil, "italy", testlandA},
		{990000002, "Enclave E", nil, "italy", enclaveE},
		{990000003, "Testland B", strPtr("pe"), "nepal", testlandB},
	} {
		if _, err := tx.Exec(ctx, `
			INSERT INTO public.osm_boundaries (osm_id, name, boundary_type, admin_level, country_code, source_region, geom)
			VALUES ($1, $2, 'administrative', 2, $3, $4, ST_GeomFromText($5, 4326))`,
			row.osmID, row.name, row.code, row.region, row.wkt); err != nil {
			t.Fatalf("insert boundary %s: %v", row.name, err)
		}
	}
	return ctx, tx
}

func assertCountryAt(t *testing.T, ctx context.Context, q countryQuerier, lat, lng float64, wantName, wantCode string) {
	t.Helper()
	got, err := countryAtPoint(ctx, q, lat, lng)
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

	assertCountryAt(t, ctx, tx, -58, 151, "Testland A", "IT")
	assertCountryAt(t, ctx, tx, -55.5, 152.5, "Enclave E", "")
	assertCountryAt(t, ctx, tx, -58, 158, "Testland B", "PE")
	assertCountryAt(t, ctx, tx, -58, 170, "", "")

	// The same enclave imported from its own region carries the code.
	if _, err := tx.Exec(ctx, `
		INSERT INTO public.osm_boundaries (osm_id, name, boundary_type, admin_level, source_region, geom)
		VALUES (990000002, 'Enclave E', 'administrative', 2, 'san-marino', ST_GeomFromText($1, 4326))`, enclaveE); err != nil {
		t.Fatalf("insert duplicate enclave: %v", err)
	}
	assertCountryAt(t, ctx, tx, -55.5, 152.5, "Enclave E", "SM")
}

func TestCountryAtPointWithoutCountryCodeColumn(t *testing.T) {
	ctx, tx := countryBoundaryTestTx(t)
	if _, err := tx.Exec(ctx, `ALTER TABLE public.osm_boundaries DROP COLUMN country_code`); err != nil {
		t.Fatalf("drop country_code: %v", err)
	}

	assertCountryAt(t, ctx, tx, -58, 151, "Testland A", "IT")
	// Without the stored code, B falls back to its region's code.
	assertCountryAt(t, ctx, tx, -58, 158, "Testland B", "NP")

	if _, err := tx.Exec(ctx, `ALTER TABLE public.osm_boundaries DROP COLUMN source_region`); err != nil {
		t.Fatalf("drop source_region: %v", err)
	}
	assertCountryAt(t, ctx, tx, -58, 151, "Testland A", "")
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
const trackAcrossFixtures = "LINESTRING(151 -55.5, 158 -55.5)"

func TestRefreshVisitedCountriesFromTrackBoundaries(t *testing.T) {
	ctx, tx := countryBoundaryTestTx(t)
	activityID := insertCountryTestActivity(t, ctx, tx, trackAcrossFixtures, strPtr("ch"))

	if err := refreshActivityVisitedCountries(ctx, tx, activityID); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	// CH from the start point; IT and PE from the crossed boundaries; the
	// enclave contributes no code.
	if got, want := visitedCountries(t, ctx, tx, activityID), []string{"CH", "IT", "PE"}; !slices.Equal(got, want) {
		t.Fatalf("visited_country_codes = %#v, want %#v", got, want)
	}
}

func TestRefreshVisitedCountriesWithoutCountryCodeColumn(t *testing.T) {
	ctx, tx := countryBoundaryTestTx(t)
	activityID := insertCountryTestActivity(t, ctx, tx, trackAcrossFixtures, nil)
	if _, err := tx.Exec(ctx, `ALTER TABLE public.osm_boundaries DROP COLUMN country_code`); err != nil {
		t.Fatalf("drop country_code: %v", err)
	}

	if err := refreshActivityVisitedCountries(ctx, tx, activityID); err != nil {
		t.Fatalf("refresh without country_code column: %v", err)
	}
	if got, want := visitedCountries(t, ctx, tx, activityID), []string{"IT", "NP"}; !slices.Equal(got, want) {
		t.Fatalf("visited_country_codes = %#v, want %#v", got, want)
	}
}

func TestRefreshVisitedCountriesWithoutTrackOrMatch(t *testing.T) {
	ctx, tx := countryBoundaryTestTx(t)

	noTrack := insertCountryTestActivity(t, ctx, tx, "", nil)
	noMatch := insertCountryTestActivity(t, ctx, tx, "LINESTRING(170 -58, 171 -58)", nil)
	for _, id := range []string{noTrack, noMatch} {
		if err := refreshActivityVisitedCountries(ctx, tx, id); err != nil {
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

	if err := refreshActivityVisitedCountries(ctx, tx, activityID); err != nil {
		t.Fatalf("refresh without osm_boundaries: %v", err)
	}
	if got, want := visitedCountries(t, ctx, tx, activityID), []string{"AT"}; !slices.Equal(got, want) {
		t.Fatalf("visited_country_codes = %#v, want %#v", got, want)
	}
}
