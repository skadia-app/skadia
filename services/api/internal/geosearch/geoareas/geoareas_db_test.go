package geoareas

import (
	"context"
	"errors"
	"math"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/geosearch"
)

func box(minLng, minLat, maxLng, maxLat float64) string {
	return "ST_MakeEnvelope(" + strings.Join([]string{ftoa(minLng), ftoa(minLat), ftoa(maxLng), ftoa(maxLat)}, ",") + ", 4326)"
}

func ftoa(f float64) string {
	return strconv.FormatFloat(f, 'f', -1, 64)
}

// testTx opens a transaction on the test database with synthetic
// boundaries, settlements and streets around 47 N 10 E:
//
//   - state "Wzstate" (level 4) over everything, county "Wzcounty" (level 6)
//     and municipality "Wztown" (level 8) with the town "Wztown";
//   - the hamlet "Wzriver" in Wztown;
//   - the city "Wzbig" at 48 N 12 E without a municipality boundary;
//   - two villages "Wztwin" without boundaries.
func testTx(t *testing.T) pgx.Tx {
	t.Helper()
	pool := testdb.Open(t)
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	stmts := []string{
		`INSERT INTO osm_boundaries (osm_id, name, admin_level, boundary_type, geom) VALUES
			(-1200001, 'Wzstate', 4, 'administrative', ` + box(9, 46, 14, 50) + `),
			(-1200002, 'Wzcounty', 6, 'administrative', ` + box(9.8, 46.8, 10.4, 47.2) + `),
			(-1200003, 'Wztown', 8, 'administrative', ` + box(9.95, 46.95, 10.05, 47.05) + `)`,
		`INSERT INTO osm_pois (osm_id, name, category, type, subtype, geom, osm_type) VALUES
			(-1200101, 'Wztown', 'settlement', 'place', 'town', ST_SetSRID(ST_MakePoint(10, 47), 4326), 'N'),
			(-1200102, 'Wzriver', 'settlement', 'place', 'hamlet', ST_SetSRID(ST_MakePoint(10.02, 47.01), 4326), 'N'),
			(-1200103, 'Wzbig', 'settlement', 'place', 'city', ST_SetSRID(ST_MakePoint(12, 48), 4326), 'N'),
			(-1200104, 'Wztwin', 'settlement', 'place', 'village', ST_SetSRID(ST_MakePoint(11, 46.5), 4326), 'N'),
			(-1200105, 'Wztwin', 'settlement', 'place', 'village', ST_SetSRID(ST_MakePoint(13, 46.5), 4326), 'N'),
			(-1200106, 'Wzmuster', 'settlement', 'place', 'village', ST_SetSRID(ST_MakePoint(9.5, 46.2), 4326), 'N'),
			(-1200107, 'Wzmusterberg', 'settlement', 'place', 'village', ST_SetSRID(ST_MakePoint(9.6, 46.2), 4326), 'N'),
			(-1200108, 'Wzcaseton', 'settlement', 'place', 'village', ST_SetSRID(ST_MakePoint(9.4, 46.1), 4326), 'N'),
			(-1200109, 'WZCASETON', 'settlement', 'place', 'village', ST_SetSRID(ST_MakePoint(9.41, 46.1), 4326), 'N')`,
	}
	street := func(id int64, lng, lat float64) string {
		return `INSERT INTO osm_ways (osm_id, name, highway, geom) VALUES (` + strconv.FormatInt(-id, 10) + `, 'Wzlane', 'residential',
			ST_SetSRID(ST_MakeLine(ST_MakePoint(` + ftoa(lng) + `, ` + ftoa(lat) + `), ST_MakePoint(` + ftoa(lng+0.001) + `, ` + ftoa(lat) + `)), 4326))`
	}
	stmts = append(stmts,
		street(1200201, 10.02, 47.01), // in Wztown
		street(1200202, 10.3, 47.1),   // in the county, outside Wztown
		street(1200203, 12.1, 48.02),  // 8 km from Wzbig
		street(1200204, 12.4, 48.1),   // 31 km from Wzbig
		street(1200205, 11.01, 46.5),  // next to the first Wztwin
		street(1200206, 13.01, 46.5),  // next to the second Wztwin
		street(1200207, 12.0, 46.5),   // between the two, 76 km from both
	)
	for _, stmt := range stmts {
		if _, err := tx.Exec(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	return tx
}

func testResolver(tx pgx.Tx) *Resolver {
	return &Resolver{Q: tx, Country: func(ctx context.Context, lat, lng float64) (*database.CountryBoundary, error) {
		return &database.CountryBoundary{Name: "Wzland", Code: "XL"}, nil
	}}
}

func TestAreasDescribePoints(t *testing.T) {
	tx := testTx(t)
	areas, err := testResolver(tx).Areas(context.Background(), []geosearch.AreaPoint{
		{Lat: 47.01, Lng: 10.021, Street: true},
		{Lat: 47, Lng: 10},
		{Lat: 47.1, Lng: 10.3, Street: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []geosearch.Area{
		{Locality: "Wzriver", Municipality: "Wztown", District: "Wzcounty", State: "Wzstate", Country: "Wzland", CountryCode: "XL"},
		// A place gets no locality.
		{Municipality: "Wztown", District: "Wzcounty", State: "Wzstate", Country: "Wzland", CountryCode: "XL"},
		// Level 6 is the municipality there, so no district; no settlement
		// within 1.5 km.
		{Municipality: "Wzcounty", State: "Wzstate", Country: "Wzland", CountryCode: "XL"},
	}
	for i := range want {
		if areas[i] == nil || *areas[i] != want[i] {
			t.Errorf("point %d: area %+v, want %+v", i, areas[i], want[i])
		}
	}
}

func TestDistrictRules(t *testing.T) {
	for _, tc := range []struct {
		area    database.AdminArea
		country string
		want    string
	}{
		{database.AdminArea{Municipality: "Town", Level6: "County", State: "State"}, "XL", "County"},
		{database.AdminArea{Municipality: "County", Level6: "County", State: "State"}, "XL", ""},
		{database.AdminArea{Municipality: "Town", Level5: "Province", State: "State"}, "IT", "Province"},
		{database.AdminArea{Municipality: "Town", Level5: "Region", State: "State"}, "DE", ""},
		{database.AdminArea{Municipality: "Town", Level5: "Region", State: "State"}, "CH", ""},
		{database.AdminArea{Municipality: "Town", Level5: "Region", State: "Region"}, "GR", ""},
	} {
		if got := district(tc.area, tc.country); got != tc.want {
			t.Errorf("%+v %s: district %q, want %q", tc.area, tc.country, got, tc.want)
		}
	}
}

func search(t *testing.T, tx pgx.Tx, query string) geosearch.LocalResult {
	t.Helper()
	s := geosearch.NewLocalDBSearcher(tx)
	s.Areas = testResolver(tx)
	res, err := s.SearchLocal(context.Background(), geosearch.SearchOptions{Query: query, Type: "all", Limit: 10})
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return res
}

func streetsNear(results []geosearch.Result) []string {
	var out []string
	for _, r := range results {
		if r.Type == "street" {
			out = append(out, ftoa(math.Round(r.Lng*10)/10))
		}
	}
	return out
}

// P2: "Street, Locality" keeps the results in the locality's area: its
// municipality boundary, the radius of a city without one, the areas of
// several places of the name.
func TestLocalSearchLimitsToLocality(t *testing.T) {
	tx := testTx(t)
	for query, want := range map[string]string{
		"Wzlane, Wztown":         "10",
		"Wzlane, wztown":         "10",
		"Wzlane 4, 12345 Wztown": "10",
		"Wzlane, Wzbig":          "12.1",
		"Wzlane, Wztwin":         "11,13",
		"Wzlane 4 12345 Wztown":  "10",
	} {
		res := search(t, tx, query)
		streets := streetsNear(res.Results)
		slices.Sort(streets)
		if got := strings.Join(streets, ","); got != want {
			t.Errorf("%s: streets at lng %s, want %s", query, got, want)
		}
		if res.LocalityUnresolved {
			t.Errorf("%s: locality unresolved", query)
		}
		for _, r := range res.Results {
			if r.Area == nil || r.Area.CountryCode != "XL" {
				t.Errorf("%s: result %s without area", query, r.Name)
			}
		}
	}
	// The locality alone (with postcode) returns the place.
	res := search(t, tx, "12345 Wztown")
	if len(res.Results) != 1 || res.Results[0].Name != "Wztown" || !res.AddressDetected {
		t.Fatalf("locality only: %+v", res)
	}
}

// P5: an unknown or ambiguous locality does not filter and is reported.
func TestLocalSearchUnresolvedLocality(t *testing.T) {
	tx := testTx(t)
	for _, query := range []string{"Wzlane, Wzmu", "Wzlane, Wznowhere"} {
		res := search(t, tx, query)
		if !res.LocalityUnresolved || len(streetsNear(res.Results)) != 7 {
			t.Errorf("%s: unresolved %v, streets %v, want all 7 streets unfiltered", query, res.LocalityUnresolved, streetsNear(res.Results))
		}
	}
	// A single name that starts with the locality resolves.
	if res := search(t, tx, "Wzlane, Wzbi"); res.LocalityUnresolved || strings.Join(streetsNear(res.Results), ",") != "12.1" {
		t.Errorf("prefix locality: unresolved %v, streets %v", res.LocalityUnresolved, streetsNear(res.Results))
	}
}

// Spellings of one name in other case are one locality, not an ambiguous
// prefix.
func TestLocalityPrefixIgnoresCase(t *testing.T) {
	tx := testTx(t)
	found, err := testResolver(tx).LocalityCandidates(context.Background(), "Wzcase", nil)
	if err != nil {
		t.Fatal(err)
	}
	if found.Ambiguous || found.Exact || len(found.Places) != 2 {
		t.Fatalf("candidates %+v, want both spellings of Wzcaseton", found)
	}
}

// A failing country lookup leaves the other parts of the area.
func TestAreasWithoutCountry(t *testing.T) {
	tx := testTx(t)
	r := &Resolver{Q: tx, Country: func(context.Context, float64, float64) (*database.CountryBoundary, error) {
		return nil, errors.New("country index unavailable")
	}}
	areas, err := r.Areas(context.Background(), []geosearch.AreaPoint{{Lat: 47, Lng: 10}})
	if err != nil {
		t.Fatal(err)
	}
	want := geosearch.Area{Municipality: "Wztown", District: "Wzcounty", State: "Wzstate"}
	if areas[0] == nil || *areas[0] != want {
		t.Fatalf("area %+v, want %+v", areas[0], want)
	}
}

// With a resolved locality the search ranks from the locality, but reports
// the distance from the reference point.
func TestLocalSearchReportsDistanceFromReference(t *testing.T) {
	tx := testTx(t)
	s := geosearch.NewLocalDBSearcher(tx)
	s.Areas = testResolver(tx)
	ref := geosearch.Point{Lat: 47, Lng: 10}
	res, err := s.SearchLocal(context.Background(), geosearch.SearchOptions{Query: "Wzlane, Wzbig", Type: "all", Limit: 10, Near: &ref})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Results) != 1 || res.Results[0].DistanceM == nil || *res.Results[0].DistanceM < 150000 {
		t.Fatalf("results %+v, want the street near Wzbig about 170 km from the reference point", res.Results)
	}
}

func TestLocalSearchUsesPlacePointInMunicipality(t *testing.T) {
	tx := testTx(t)
	if _, err := tx.Exec(t.Context(), `
        INSERT INTO osm_pois (osm_id, name, category, type, subtype, geom, osm_type) VALUES
        (-1200301,'Zzinside','settlement','place','village',
            ST_GeomFromText('POLYGON((10 47,10.12 47,10.12 47.01,10.01 47.01,10.01 47.06,10 47.06,10 47))',4326),'W'),
        (-1200302,'Zzoutside','settlement','place','village',ST_MakeEnvelope(10.04,47,10.15,47.02,4326),'W')`); err != nil {
		t.Fatal(err)
	}
	found, err := testResolver(tx).LocalityCandidates(t.Context(), "Zzinside", nil)
	if err != nil || len(found.Places) != 1 || math.Abs(found.Places[0].Lng-10.005) > 1e-8 {
		t.Errorf("locality: %+v, %v", found, err)
	}
	res := search(t, tx, "Zz, Wztown")
	if res.LocalityUnresolved || len(res.Results) != 1 || res.Results[0].Name != "Zzinside" || math.Abs(res.Results[0].Lng-10.005) > 1e-8 {
		t.Fatalf("municipality results: %+v", res)
	}
}

func TestLocalSearchReportsDistanceToOutline(t *testing.T) {
	tx := testTx(t)
	if _, err := tx.Exec(t.Context(), `INSERT INTO osm_pois(osm_id,osm_type,name,category,type,subtype,geom)
		VALUES (-1200303,'W','Zzflat','settlement','place','village',ST_MakeEnvelope(10,47,10.04,47.02,4326))`); err != nil {
		t.Fatal(err)
	}
	s := geosearch.NewLocalDBSearcher(tx)
	s.Areas = testResolver(tx)
	ref := geosearch.Point{Lat: 47.001, Lng: 10.001}
	for _, query := range []string{"Zzflat", "Zzflat, Wztown", "12345 Zzflat"} {
		res, err := s.SearchLocal(t.Context(), geosearch.SearchOptions{Query: query, Type: "place", Limit: 10, Near: &ref})
		if err != nil || len(res.Results) != 1 || res.Results[0].DistanceM == nil || *res.Results[0].DistanceM != 0 {
			t.Errorf("%s: want distance zero inside the outline, got %+v, %v", query, res.Results, err)
		}
	}
}
