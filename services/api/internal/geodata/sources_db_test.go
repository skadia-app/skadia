package geodata

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/osm"
)

func chooseCodes(ws []PlanWarning) []string {
	var out []string
	for _, w := range ws {
		out = append(out, w.Code)
	}
	return out
}

// hasSubdivisions reports whether the catalogue has a subdivision below id.
func hasSubdivisions(id string) bool {
	return slices.ContainsFunc(osm.Regions, func(r osm.Region) bool {
		return r.Parent == id && r.Class == osm.ClassSubdivision
	})
}

func TestChooseSourcesDB(t *testing.T) {
	tx := adoptTestTx(t)
	ctx := context.Background()
	for _, tc := range []struct {
		name  string
		box   BBox
		want  []string
		warns []string
	}{
		{"one country without subdivisions", BBox{MinLon: 6.0, MinLat: 49.6, MaxLon: 6.2, MaxLat: 49.8}, []string{"luxembourg"}, nil},
		// The rectangle decides the answer: a larger one touches Bavaria.
		{"tyrol", BBox{MinLon: 10.8, MinLat: 46.6, MaxLon: 12.4, MaxLat: 47.3}, []string{"austria", "nord-est"}, nil},
		{"inside one subdivision", BBox{MinLon: 11.5, MinLat: 48.0, MaxLon: 11.7, MaxLat: 48.2}, []string{"bayern"}, nil},
		{"across three subdivisions", BBox{MinLon: 9.0, MinLat: 49.3, MaxLon: 10.5, MaxLat: 49.9}, []string{"germany"}, nil},
		// Rule 4a: the covered candidates are dropped.
		{"inside liechtenstein", BBox{MinLon: 9.51, MinLat: 47.13, MaxLon: 9.56, MaxLat: 47.18}, []string{"liechtenstein"}, nil},
		// Monaco is a country of its own: its file stays although the French
		// subdivision covers the rectangle (a country is never dropped).
		{"monaco", BBox{MinLon: 7.40, MinLat: 43.72, MaxLon: 7.44, MaxLat: 43.76}, []string{"monaco", "provence-alpes-cote-d-azur"}, nil},
		// The south edge crosses into Austria by a sliver that lies inside
		// bayern's buffer: austria stays, it is the only source of its country.
		{"edge just across DE/AT", BBox{MinLon: 12.05, MinLat: 47.62, MaxLon: 12.15, MaxLat: 47.80}, []string{"austria", "bayern"}, nil},
		{"berlin enclave", BBox{MinLon: 13.3, MinLat: 52.45, MaxLon: 13.5, MaxLat: 52.55}, []string{"berlin"}, nil},
		{"coast", BBox{MinLon: 4.0, MinLat: 52.9, MaxLon: 5.0, MaxLat: 53.5}, []string{"netherlands"}, []string{WarnOutsideCoverage}},
		{"two countries from subdivisions", BBox{MinLon: 10.5, MinLat: 46.6, MaxLon: 12.5, MaxLat: 47.5},
			[]string{"austria", "bayern", "nord-est"}, []string{WarnApproximateBorder}},
		// san-marino no longer exists upstream: skipped, and no warning,
		// because italy covers its part of the rectangle.
		{"source missing covered", BBox{MinLon: 12.40, MinLat: 43.90, MaxLon: 12.50, MaxLat: 43.98}, []string{"italy"}, nil},
		// Rule 2 counts the other countries' sources as coverage. germany's
		// buffer reaches into Luxembourg by a strip outside saarland
		// (4.5 % of germany's part), which luxembourg covers.
		{"LU/DE border", BBox{MinLon: 6.33, MinLat: 49.48, MaxLon: 6.42, MaxLat: 49.54}, []string{"luxembourg", "saarland"}, nil},
		// france's buffer strip in Germany lies in saarland.
		{"FR/DE border", BBox{MinLon: 6.38, MinLat: 49.47, MaxLon: 6.45, MaxLat: 49.52},
			[]string{"lorraine", "saarland"}, []string{WarnApproximateBorder}},
		// Both countries come from subdivisions, each covered by the
		// other's: france is switched first (larger), then germany, and
		// france stays covered under germany's subdivisions.
		{"FR/DE border, two German subdivisions", BBox{MinLon: 7.22, MinLat: 49.03, MaxLon: 7.52, MaxLat: 49.23},
			[]string{"lorraine", "rheinland-pfalz", "saarland"}, []string{WarnApproximateBorder}},
		// The French part is covered by two French subdivisions and andorra.
		{"AD/FR border", BBox{MinLon: 1.65, MinLat: 42.55, MaxLon: 1.75, MaxLat: 42.61},
			[]string{"andorra", "languedoc-roussillon", "midi-pyrenees"}, nil},
		// belgium is a country file, but the catalogue has no subdivisions
		// of Belgium; germany comes from its subdivision.
		{"BE/LU/DE border", BBox{MinLon: 5.70, MinLat: 49.95, MaxLon: 6.20, MaxLat: 50.20},
			[]string{"belgium", "luxembourg", "rheinland-pfalz"}, nil},
		// The azores have no country code and their polygon lies inside
		// portugal's: they count as Portugal, so rule 4a keeps only one of
		// the two files. On the islands the azores cover portugal's part.
		{"azores island", BBox{MinLon: -25.9, MinLat: 37.7, MaxLon: -25.1, MaxLat: 37.9}, []string{"azores"}, nil},
		// portugal's polygon reaches farther out to sea than the azores'
		// (4.5 % and 79 % of its part here): portugal holds the azores' data
		// too and stays alone.
		{"azores west edge", BBox{MinLon: -31.6, MinLat: 39.3, MaxLon: -31.0, MaxLat: 39.8}, []string{"portugal"}, nil},
		{"sea north of the azores", BBox{MinLon: -30, MinLat: 40, MaxLon: -29, MaxLat: 41}, []string{"portugal"}, []string{WarnOutsideCoverage}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := ChooseSources(ctx, tx, tc.box)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(c.Sources, tc.want) || !slices.Equal(chooseCodes(c.Warnings), tc.warns) {
				t.Fatalf("got %v %+v, want %v %v", c.Sources, c.Warnings, tc.want, tc.warns)
			}
			for _, id := range c.Sources {
				r, _ := osm.RegionByID(id)
				if r.Class == osm.ClassCollection || r.Class == osm.ClassContinent {
					t.Fatalf("source %s is a %s", id, r.Class)
				}
				// Border rectangles never take the file of a country the
				// catalogue subdivides: small sources cover them.
				if strings.Contains(tc.name, " border") && hasSubdivisions(id) {
					t.Fatalf("source %s is the file of a subdivided country", id)
				}
			}
			if err := ValidateAreaSources(Area{ID: "area-00000000", Kind: AreaKindBBox, SourceIDs: c.Sources}); err != nil {
				t.Fatal(err)
			}
		})
	}
	c, _ := ChooseSources(ctx, tx, BBox{MinLon: 10.5, MinLat: 46.6, MaxLon: 12.5, MaxLat: 47.5})
	if p := c.Warnings[0].Params; p["a"] != "DE" || p["b"] != "IT" {
		t.Fatalf("border params = %v", p)
	}

	// Over the open sea nothing intersects.
	_, err := ChooseSources(ctx, tx, BBox{MinLon: -30, MinLat: 30, MaxLon: -29, MaxLat: 31})
	var ae *AreaError
	if !errors.As(err, &ae) || ae.Code != CodeNoSource || !errors.Is(err, ErrInvalidArea) {
		t.Fatalf("open sea = %v", err)
	}
}

// A country file on disk is used instead of its subdivisions (rule 3).
// Only the azores lie inside a country's polygon; every other territory
// stays a country of its own.
func TestEnclosingCountryDB(t *testing.T) {
	tx := adoptTestTx(t)
	ctx := context.Background()
	for _, r := range osm.Regions {
		if r.Class != osm.ClassTerritory {
			continue
		}
		got, err := enclosingCountry(ctx, tx, r)
		if err != nil {
			t.Fatal(err)
		}
		want := ""
		if r.ID == "azores" {
			want = "portugal"
		}
		if got != want {
			t.Errorf("%s: enclosing country %q, want %q", r.ID, got, want)
		}
	}
}

func TestChooseSourcesDB_PresentCountryFile(t *testing.T) {
	tx := adoptTestTx(t)
	ctx := context.Background()
	munich := BBox{MinLon: 11.5, MinLat: 48.0, MaxLon: 11.7, MaxLat: 48.2}
	de, _ := osm.RegionByID("germany")
	if err := UpsertSource(ctx, tx, Source{ID: "germany", PBFURL: de.URL, State: SourcePresent,
		SizeBytes: ptr(int64(4000 * mb))}); err != nil {
		t.Fatal(err)
	}
	c, err := ChooseSources(ctx, tx, munich)
	if err != nil || !slices.Equal(c.Sources, []string{"germany"}) {
		t.Fatalf("present country file: %v %v", c.Sources, err)
	}
	// Known only (not on disk): the subdivision again.
	if _, err := tx.Exec(ctx, `UPDATE geo_sources SET state = 'known' WHERE id = 'germany'`); err != nil {
		t.Fatal(err)
	}
	if c, err := ChooseSources(ctx, tx, munich); err != nil || !slices.Equal(c.Sources, []string{"bayern"}) {
		t.Fatalf("known country file: %v %v", c.Sources, err)
	}
}

// Every catalogue polygon is a valid PostGIS geometry as stored and after
// ST_MakeValid, as the source choice applies it, and stays an areal geometry
// with its area.
func TestCatalogPolygonsValidDB(t *testing.T) {
	tx := adoptTestTx(t)
	ctx := context.Background()
	var ids, polys []string
	for _, r := range osm.Regions {
		if p, ok := osm.RegionPolygon(r.ID); ok {
			ids, polys = append(ids, r.ID), append(polys, string(p))
		}
	}
	if len(ids) < 500 {
		t.Fatalf("only %d polygons", len(ids))
	}
	rows, err := tx.Query(ctx, `
		WITH g AS (SELECT t.id, ST_GeomFromGeoJSON(t.gj) AS raw FROM unnest($1::text[], $2::text[]) AS t(id, gj)),
		     v AS (SELECT id, raw, ST_MakeValid(raw) AS fixed FROM g)
		SELECT id, ST_IsValid(raw), ST_IsValidReason(raw), ST_IsValid(fixed), ST_Dimension(fixed),
		       ST_Area(fixed), ST_Area(raw)
		  FROM v`, ids, polys)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var (
			id, reason         string
			rawOK, fixedOK     bool
			dim                int
			fixedArea, rawArea float64
		)
		if err := rows.Scan(&id, &rawOK, &reason, &fixedOK, &dim, &fixedArea, &rawArea); err != nil {
			t.Fatal(err)
		}
		n++
		// The generator drops nested shells and refuses touching rings, so
		// every polygon is valid as stored; ST_MakeValid in the queries is
		// only a safety net.
		if !rawOK {
			t.Errorf("polygon of %s is not valid as stored: %s", id, reason)
		}
		if !fixedOK || dim != 2 || fixedArea <= 0 {
			t.Errorf("polygon of %s: valid %v, dimension %d, area %v", id, fixedOK, dim, fixedArea)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if n != len(ids) {
		t.Fatalf("checked %d of %d", n, len(ids))
	}
}

func TestRefreshSourceURLsDB(t *testing.T) {
	tx := adoptTestTx(t)
	ctx := context.Background()
	li, _ := osm.RegionByID("liechtenstein")
	ie, _ := osm.RegionByID("ireland") // alias of the upstream entry
	at, _ := osm.RegionByID("austria")
	old := "https://example.invalid/old-updates"
	// The same feed under the older path scheme.
	atOld := strings.TrimSuffix(at.UpdatesURL, "/updates") + "-updates"
	// A moved entry: its old path (old scheme) names another feed.
	mk, _ := osm.RegionByID("north-macedonia")
	mkOld := strings.TrimSuffix(mk.UpdatesURL, "/macedonia/updates") + "/north-macedonia-updates"
	for _, s := range []Source{
		{ID: "liechtenstein", PBFURL: "https://example.invalid/li.osm.pbf", ReplicationURL: &old, State: SourcePresent,
			SizeBytes: ptr(int64(3 * mb)), Sequence: ptr(int64(4700)), SourceTimestamp: ptr(time.Now().UTC())},
		{ID: "austria", PBFURL: at.URL, ReplicationURL: &atOld, State: SourcePresent, Sequence: ptr(int64(4800))},
		{ID: "north-macedonia", PBFURL: mk.URL, ReplicationURL: &mkOld, State: SourcePresent, Sequence: ptr(int64(4900))},
		{ID: "ireland", PBFURL: "https://example.invalid/ie.osm.pbf", State: SourceKnown},
		{ID: "testland", PBFURL: "https://example.invalid/tl.osm.pbf", ReplicationURL: &old, State: SourceKnown},
	} {
		if err := UpsertSource(ctx, tx, s); err != nil {
			t.Fatal(err)
		}
	}
	n, err := RefreshSourceURLs(ctx, tx)
	if err != nil || n != 4 {
		t.Fatalf("changed %d, %v", n, err)
	}
	// Another feed: the sequence counted in the old one is cleared, the
	// file stays present with its timestamp.
	s, _ := GetSource(ctx, tx, "liechtenstein")
	if s.PBFURL != li.URL || s.ReplicationURL == nil || *s.ReplicationURL != li.UpdatesURL ||
		s.State != SourcePresent || s.Sequence != nil || s.SourceTimestamp == nil {
		t.Fatalf("liechtenstein = %+v", s)
	}
	// The moved entry resets too.
	s, _ = GetSource(ctx, tx, "north-macedonia")
	if s.ReplicationURL == nil || *s.ReplicationURL != mk.UpdatesURL || s.Sequence != nil {
		t.Fatalf("north-macedonia = %+v", s)
	}
	// The same feed under the older path scheme keeps its sequence.
	s, _ = GetSource(ctx, tx, "austria")
	if s.ReplicationURL == nil || *s.ReplicationURL != at.UpdatesURL || s.Sequence == nil || *s.Sequence != 4800 {
		t.Fatalf("austria = %+v", s)
	}
	s, _ = GetSource(ctx, tx, "ireland")
	if s.PBFURL != ie.URL || s.ReplicationURL == nil || *s.ReplicationURL != ie.UpdatesURL {
		t.Fatalf("ireland = %+v", s)
	}
	// Not in the catalogue: untouched.
	s, _ = GetSource(ctx, tx, "testland")
	if s.PBFURL != "https://example.invalid/tl.osm.pbf" || *s.ReplicationURL != old {
		t.Fatalf("testland = %+v", s)
	}
	if n, err := RefreshSourceURLs(ctx, tx); err != nil || n != 0 {
		t.Fatalf("second call changed %d, %v", n, err)
	}
}

var rectangleIDPattern = regexp.MustCompile(`^area-[0-9a-f]{8}$`)

func TestCreateRectangleAreaDB(t *testing.T) {
	tx := adoptTestTx(t)
	ctx := context.Background()
	tyrol := BBox{MinLon: 10.8, MinLat: 46.6, MaxLon: 12.4, MaxLat: 47.3}
	a, choice, err := CreateRectangleArea(ctx, tx, NewRectangle{Label: " Tirol ", BBox: tyrol,
		Features: []Feature{FeatureOSMData}, AutoUpdate: true}, 25, ActionOptions{IgnoreDisk: true})
	if err != nil {
		t.Fatal(err)
	}
	if !rectangleIDPattern.MatchString(a.ID) || a.Kind != AreaKindBBox || a.Label != "Tirol" || a.BBox != tyrol ||
		!slices.Equal(a.SourceIDs, []string{"austria", "nord-est"}) || !slices.Equal(choice.Sources, a.SourceIDs) ||
		a.DesiredRev != 1 || a.ManualRequestedAt == nil || !a.ManualIgnoreDisk {
		t.Fatalf("area = %+v", a)
	}
	ne, _ := osm.RegionByID("nord-est")
	s, err := GetSource(ctx, tx, "nord-est")
	if err != nil || s.State != SourceKnown || s.PBFURL != ne.URL {
		t.Fatalf("source = %+v %v", s, err)
	}
	if err := ValidateAreaSources(a); err != nil {
		t.Fatal(err)
	}

	var ae *AreaError
	_, _, err = CreateRectangleArea(ctx, tx, NewRectangle{Label: "Groß", BBox: BBox{MinLon: 0, MinLat: 40, MaxLon: 6, MaxLat: 45},
		Features: []Feature{FeatureOSMData}}, 25, ActionOptions{})
	if !errors.As(err, &ae) || ae.Code != CodeBBoxInvalid || ae.Params["rule"] != RectangleRuleArea {
		t.Fatalf("too large = %v", err)
	}
	_, _, err = CreateRectangleArea(ctx, tx, NewRectangle{Label: "Meer", BBox: BBox{MinLon: -30, MinLat: 30, MaxLon: -29, MaxLat: 31},
		Features: []Feature{FeatureOSMData}}, 25, ActionOptions{})
	if !errors.As(err, &ae) || ae.Code != CodeNoSource {
		t.Fatalf("open sea = %v", err)
	}
	_, _, err = CreateRectangleArea(ctx, tx, NewRectangle{Label: "  ", BBox: tyrol, Features: []Feature{FeatureOSMData}}, 25, ActionOptions{})
	if !errors.Is(err, ErrInvalidArea) {
		t.Fatalf("empty label = %v", err)
	}
}

// CreateArea enforces the sources of the kind.
func TestCreateAreaSourceInvariantDB(t *testing.T) {
	tx := adoptTestTx(t)
	ctx := context.Background()
	box := BBox{MinLon: 11, MinLat: 47, MaxLon: 11.5, MaxLat: 47.2}
	var ae *AreaError
	for _, tc := range []struct {
		name string
		n    NewArea
	}{
		{"catalogue area with another source", NewArea{ID: "austria", Kind: AreaKindCatalog,
			Sources: []NewSource{{ID: "germany", PBFURL: "https://example.invalid/de"}}}},
		{"catalogue area with two sources", NewArea{ID: "austria", Kind: AreaKindCatalog,
			Sources: []NewSource{{ID: "austria", PBFURL: "https://example.invalid/at"}, {ID: "germany", PBFURL: "https://example.invalid/de"}}}},
		{"rectangle without source", NewArea{ID: "area-0000abcd", Kind: AreaKindBBox}},
		{"rectangle from a collection", NewArea{ID: "area-0000abcd", Kind: AreaKindBBox,
			Sources: []NewSource{{ID: "alps", PBFURL: "https://example.invalid/alps"}}}},
		{"rectangle from an unknown source", NewArea{ID: "area-0000abcd", Kind: AreaKindBBox,
			Sources: []NewSource{{ID: "testland", PBFURL: "https://example.invalid/tl"}}}},
		{"rectangle from a vanished source", NewArea{ID: "area-0000abcd", Kind: AreaKindBBox,
			Sources: []NewSource{{ID: "san-marino", PBFURL: "https://example.invalid/sm"}}}},
		{"rectangle with a catalogue id", NewArea{ID: "tirol", Kind: AreaKindBBox,
			Sources: []NewSource{{ID: "austria", PBFURL: "https://example.invalid/at"}}}},
	} {
		tc.n.Label, tc.n.BBox, tc.n.Features = "X", box, []Feature{FeatureOSMData}
		if _, err := CreateArea(ctx, tx, tc.n, ActionOptions{}); !errors.As(err, &ae) || ae.Code != CodeSourcesInvalid {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
	// InsertAreaRow keeps rectangle and catalogue ids apart.
	for _, a := range []Area{
		{ID: "tirol", Kind: AreaKindBBox, Label: "X", BBox: box, SourceIDs: []string{"austria"}},
		{ID: "area-0000abcd", Kind: AreaKindCatalog, Label: "X", BBox: box, SourceIDs: []string{"area-0000abcd"}},
	} {
		if err := InsertAreaRow(ctx, tx, a); !errors.Is(err, ErrInvalidArea) {
			t.Errorf("insert %s as %s: %v", a.ID, a.Kind, err)
		}
	}
}
