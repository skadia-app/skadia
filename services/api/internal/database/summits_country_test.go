package database

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// Synthetic rectangle area over open sea (lon -30 … -20, lat 10 … 12):
//   - real boundary "Testland XA" (code xa): lon -30 … -25;
//   - catalogue shape of XB: lon -25.5 … -20, reaching 0.5° into XA as a
//     simplified polygon does;
//   - untagged real boundary "Testland U": lon -21 … -20, inside the XB shape.
const (
	summitTestArea  = "area-0000c1a9"
	summitTestXA    = "POLYGON((-30 10, -25 10, -25 12, -30 12, -30 10))"
	summitTestXB    = "POLYGON((-25.5 10, -20 10, -20 12, -25.5 12, -25.5 10))"
	summitTestU     = "POLYGON((-21 10, -20 10, -20 12, -21 12, -21 10))"
	summitTestIDMin = int64(991000001)
)

type summitCountryFixture struct {
	ctx    context.Context
	tx     pgx.Tx
	cols   osmBoundaryColumns
	userID string
	// activityID is an activity whose track lies inside XA.
	activityID string
}

func newSummitCountryFixture(t *testing.T) summitCountryFixture {
	t.Helper()
	pool := testdb.Open(t)
	ctx := context.Background()
	lockCountryIndexTests(t, pool)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if _, err := tx.Exec(ctx, `LOCK TABLE public.osm_boundaries, public.osm_country_boundary_sources, public.osm_country_boundary_edges,
		public.osm_country_boundary_cells IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatalf("lock boundary tables: %v", err)
	}
	shapeXB, _ := CountryShapeOSMID("XB")
	for _, b := range []struct {
		osmID int64
		name  string
		code  *string
		wkt   string
	}{
		{990000101, "Testland XA", strPtr("xa"), summitTestXA},
		{shapeXB, "Testland XB", strPtr("XB"), summitTestXB},
		{990000102, "Testland U", nil, summitTestU},
	} {
		if _, err := tx.Exec(ctx, `
			INSERT INTO public.osm_boundaries (osm_id, name, boundary_type, admin_level, country_code, source_region, geom)
			VALUES ($1, $2, 'administrative', 2, $3, $4, ST_GeomFromText($5, 4326))`,
			b.osmID, b.name, b.code, summitTestArea, b.wkt); err != nil {
			t.Fatalf("insert boundary %s: %v", b.name, err)
		}
	}

	// Summits: id offset, longitude, import regions.
	summits := []struct {
		off     int64
		lng     float64
		regions []string
	}{
		{0, -28, []string{summitTestArea}},              // XA only
		{1, -25.2, []string{summitTestArea}},            // XA and the XB shape: XA wins
		{2, -22, []string{summitTestArea}},              // XB shape only
		{3, -22.5, []string{summitTestArea, "austria"}}, // mapped row wins: AT
		{4, -20.5, []string{summitTestArea}},            // untagged real wins: no code
		{5, -10, []string{summitTestArea}},              // no boundary: no code
		{6, -26, []string{"dach"}},                      // multi-country entry: XA
		{7, -10, []string{"bayern"}},                    // subdivision catalogue area: its country DE, no boundary needed
		{8, -22, []string{"arnsberg-regbez"}},           // subdivision of a subdivision inside the XB shape: DE
		{9, -10, []string{"us-pacific"}},                // grouping below a country: US
	}
	f := summitCountryFixture{ctx: ctx, tx: tx}
	f.userID = uuid.NewString()
	f.activityID = uuid.NewString()
	if _, err := tx.Exec(ctx, `
		INSERT INTO users (id, username, email, email_verified, registration_source)
		VALUES ($1, $2, $3, true, 'test')`,
		f.userID, "summit_country_"+f.userID[:8], "summit_country_"+f.userID[:8]+"@example.com"); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO activities (id, user_id, sport_type, started_at)
		VALUES ($1, $2, 'hiking', $3)`, f.activityID, f.userID, time.Now().UTC()); err != nil {
		t.Fatalf("insert activity: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO activity_tracks (activity_id, track_full)
		VALUES ($1, ST_GeomFromText('LINESTRING(-28.5 11, -27.5 11)', 4326))`, f.activityID); err != nil {
		t.Fatalf("insert track: %v", err)
	}
	for _, s := range summits {
		id := summitTestIDMin + s.off
		for _, region := range s.regions {
			if _, err := tx.Exec(ctx, `
				INSERT INTO osm_pois (osm_id, osm_type, name, category, type, subtype, ele, source_region, geom)
				VALUES ($1, 'N', $2, 'summit', 'natural', 'peak', $3, $4, ST_SetSRID(ST_MakePoint($5, 11), 4326))`,
				id, "Synthetic Peak "+string(rune('A'+s.off)), 1000+s.off, region, s.lng); err != nil {
				t.Fatalf("insert summit %d: %v", s.off, err)
			}
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO activity_geo_tags (activity_id, category, name, osm_type, osm_id, ele_m)
			VALUES ($1, 'summit', $2, 'N', $3, $4)`,
			f.activityID, "Synthetic Peak "+string(rune('A'+s.off)), id, 1000+s.off); err != nil {
			t.Fatalf("insert geo tag %d: %v", s.off, err)
		}
	}
	f.cols = probeColumns(t, ctx, tx)
	return f
}

// codes returns the summits of the collection as id offset → country codes.
func (f summitCountryFixture) codes(t *testing.T, filter SummitCollectionFilter) map[int64][]string {
	t.Helper()
	got, err := summitCollection(f.ctx, f.tx, f.cols, f.userID, filter)
	if err != nil {
		t.Fatalf("summitCollection(%+v): %v", filter, err)
	}
	out := map[int64][]string{}
	for _, s := range got {
		if s.OsmID == nil {
			t.Fatalf("summit without id: %+v", s)
		}
		out[*s.OsmID-summitTestIDMin] = s.CountryCodes
	}
	return out
}

func TestSummitCollectionCountriesOfRectangleArea(t *testing.T) {
	f := newSummitCountryFixture(t)

	got := f.codes(t, SummitCollectionFilter{})
	want := map[int64][]string{
		0: {"XA"}, 1: {"XA"}, 2: {"XB"}, 3: {"AT"}, 4: nil, 5: nil, 6: {"XA"},
		7: {"DE"}, 8: {"DE"}, 9: {"US"},
	}
	if len(got) != len(want) {
		t.Fatalf("collection = %v, want %v", got, want)
	}
	for off, w := range want {
		if !slices.Equal(got[off], w) {
			t.Errorf("summit %d codes = %v, want %v", off, got[off], w)
		}
	}

	for _, tc := range []struct {
		countries []string
		want      []int64
	}{
		{[]string{"XA"}, []int64{0, 1, 6}},
		{[]string{"xb"}, []int64{2}},
		{[]string{"AT"}, []int64{3}},
		{[]string{"de"}, []int64{7, 8}},
		{[]string{"US", "XB"}, []int64{2, 9}},
		{[]string{"XA", "XB"}, []int64{0, 1, 2, 6}},
		{[]string{"XC"}, nil},
	} {
		filtered := f.codes(t, SummitCollectionFilter{Countries: tc.countries})
		var offs []int64
		for off, codes := range filtered {
			offs = append(offs, off)
			// The filter and the returned codes agree.
			if len(codes) != 1 || !slices.ContainsFunc(tc.countries, func(c string) bool { return normalizeCountryCode(c) == codes[0] }) {
				t.Errorf("filter %v returned summit %d with codes %v", tc.countries, off, codes)
			}
		}
		slices.Sort(offs)
		if !slices.Equal(offs, tc.want) {
			t.Errorf("filter %v = summits %v, want %v", tc.countries, offs, tc.want)
		}
	}
}

// The activity inside the rectangle gets the country of the real boundary,
// also at a point the XB shape covers as well.
func TestActivityCountriesOfRectangleArea(t *testing.T) {
	f := newSummitCountryFixture(t)
	assertCountryAt(t, f.ctx, f.tx, 11, -28, "Testland XA", "XA")
	assertCountryAt(t, f.ctx, f.tx, 11, -25.2, "Testland XA", "XA")
	assertCountryAt(t, f.ctx, f.tx, 11, -22, "Testland XB", "XB")
	assertCountryAt(t, f.ctx, f.tx, 11, -20.5, "Testland U", "")

	if err := refreshActivityVisitedCountries(f.ctx, f.tx, f.cols, f.activityID); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if got, want := visitedCountries(t, f.ctx, f.tx, f.activityID), []string{"XA"}; !slices.Equal(got, want) {
		t.Fatalf("visited_country_codes = %v, want %v", got, want)
	}
}

// A catalogue shape counts for a track only where the track leaves the real
// boundaries it intersects.
func TestVisitedCountriesShapeOnlyOutsideRealBoundaries(t *testing.T) {
	f := newSummitCountryFixture(t)
	for _, tc := range []struct {
		name, track string
		want        []string
	}{
		// Inside XA, but within the XB shape's overlap.
		{"inside XA in the shape overlap", "LINESTRING(-25.4 11, -25.1 11)", []string{"XA"}},
		// Crosses from XA into XB.
		{"crossing into XB", "LINESTRING(-25.4 11, -23 11)", []string{"XA", "XB"}},
		// Only in the XB shape, no real boundary.
		{"inside the XB shape only", "LINESTRING(-23 11, -22 11)", []string{"XB"}},
		// Inside the untagged real boundary U within the XB shape.
		{"inside untagged U", "LINESTRING(-20.8 11, -20.2 11)", nil},
		// From the XB shape into U: the part before U is outside every real
		// boundary.
		{"from XB into U", "LINESTRING(-22 11, -20.5 11)", []string{"XB"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := f.tx.Exec(f.ctx, `UPDATE activity_tracks SET track_full = ST_GeomFromText($2, 4326) WHERE activity_id = $1`,
				f.activityID, tc.track); err != nil {
				t.Fatalf("update track: %v", err)
			}
			if err := refreshActivityVisitedCountries(f.ctx, f.tx, f.cols, f.activityID); err != nil {
				t.Fatalf("refresh: %v", err)
			}
			got := visitedCountries(t, f.ctx, f.tx, f.activityID)
			if len(got) == 0 {
				got = nil
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("visited_country_codes = %v, want %v", got, tc.want)
			}
		})
	}
}

// Without osm_boundaries a summit of a rectangle area has no country, and
// the area id is never returned as a code.
func TestSummitCollectionWithoutBoundaryTable(t *testing.T) {
	f := newSummitCountryFixture(t)
	if _, err := f.tx.Exec(f.ctx, `ALTER TABLE public.osm_boundaries RENAME TO osm_boundaries_moved_for_test`); err != nil {
		t.Fatalf("rename osm_boundaries: %v", err)
	}
	f.cols = probeColumns(t, f.ctx, f.tx)
	got := f.codes(t, SummitCollectionFilter{})
	for off, codes := range got {
		want := map[int64][]string{3: {"AT"}, 7: {"DE"}, 8: {"DE"}, 9: {"US"}}[off]
		if !slices.Equal(codes, want) {
			t.Errorf("summit %d codes = %v, want %v", off, codes, want)
		}
	}
}

// Catalogue entries below a country take its code for summits; the code
// fallback of untagged boundary rows does not use those codes.
func TestRegionToISOCountryAncestors(t *testing.T) {
	for region, want := range map[string]string{
		"bayern": "DE", "arnsberg-regbez": "DE", "us-pacific": "US", "us-northeast": "US",
		"germany": "DE", "guyane": "GF", "alps": "", "dach": "", "europe": "", "ile-de-clipperton": "",
		"britain-and-ireland": "",
	} {
		if got := regionToISO[region]; got != want {
			t.Errorf("regionToISO[%q] = %q, want %q", region, got, want)
		}
	}
	for region, want := range map[string]string{"bayern": "", "arnsberg-regbez": "", "us-pacific": "", "germany": "DE", "us-northeast": "US"} {
		if got := countryCodeFromRegion(region); got != want {
			t.Errorf("countryCodeFromRegion(%q) = %q, want %q", region, got, want)
		}
	}
	if !slices.Contains(mappedRegions, "bayern") {
		t.Error("bayern not among the mapped regions")
	}
}
