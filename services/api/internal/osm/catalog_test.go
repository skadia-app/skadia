package osm

import (
	"encoding/json"
	"slices"
	"sort"
	"strings"
	"testing"
	"testing/fstest"
)

func TestBilingualDefaults(t *testing.T) {
	for _, r := range Regions {
		if strings.ContainsAny(r.Name+r.Label, "<>") {
			t.Errorf("markup in %q", r.ID)
		}
	}
	r, ok := RegionByID("nord-norge")
	if !ok || !r.IsDefaultLabel("Nord-Norge (Northern Norway)") || !r.IsDefaultLabel("Nord-Norge<br />(Northern Norway)") ||
		r.IsDefaultLabel("North") || r.IsDefaultLabel("Nord-Norge<br />(Custom)") {
		t.Fatalf("wrong default for %q", r.Label)
	}
}

// legacyRegionIDs are the ids of the former hand-written region list, in
// their former order. Installed areas and import rows carry these ids.
var legacyRegionIDs = []string{
	"germany", "austria", "switzerland", "liechtenstein", "france", "andorra", "monaco", "spain",
	"portugal", "italy", "san-marino", "great-britain", "ireland", "isle-of-man", "netherlands",
	"belgium", "luxembourg", "norway", "sweden", "denmark", "finland", "iceland", "faroe-islands",
	"poland", "czech-republic", "slovakia", "hungary", "romania", "ukraine", "belarus", "moldova",
	"estonia", "latvia", "lithuania", "slovenia", "croatia", "bosnia-herzegovina", "serbia",
	"montenegro", "kosovo", "north-macedonia", "albania", "bulgaria", "greece", "turkey", "cyprus",
	"malta", "russia", "europe", "japan", "south-korea", "china", "taiwan", "mongolia", "india",
	"nepal", "pakistan", "sri-lanka", "bangladesh", "afghanistan", "central-asia", "southeast-asia",
	"philippines", "iran", "iraq", "syria", "lebanon", "jordan", "israel-and-palestine", "gcc-states",
	"yemen", "us-northeast", "us-south", "us-midwest", "us-west", "us-alaska", "canada", "mexico",
	"central-america", "brazil", "argentina", "chile", "peru", "colombia", "bolivia", "ecuador",
	"venezuela", "morocco", "egypt", "kenya", "tanzania", "ethiopia", "south-africa", "east-africa",
	"north-africa", "australia", "new-zealand",
}

func idsOfClass(c RegionClass) []string {
	var ids []string
	for _, r := range Regions {
		if r.Class == c {
			ids = append(ids, r.ID)
		}
	}
	sort.Strings(ids)
	return ids
}

func TestCatalogClassCounts(t *testing.T) {
	want := map[RegionClass]int{
		ClassCountry: 189, ClassSubdivision: 339, ClassCollection: 10,
		ClassTerritory: 8, ClassContinent: 7,
	}
	got := map[RegionClass]int{}
	missing := 0
	for _, r := range Regions {
		if r.SourceMissing {
			missing++
			continue
		}
		got[r.Class]++
	}
	for c, n := range want {
		if got[c] != n {
			t.Errorf("class %s: %d entries, want %d", c, got[c], n)
		}
	}
	if missing != 4 {
		t.Errorf("source-missing entries = %d, want 4", missing)
	}
	if len(Regions) != 557 {
		t.Errorf("catalogue has %d entries, want 557", len(Regions))
	}
}

func TestCatalogClassLists(t *testing.T) {
	cases := map[RegionClass][]string{
		ClassContinent: {"africa", "asia", "australia-oceania", "central-america", "europe", "north-america", "south-america"},
		// Includes the three source-missing groupings.
		ClassCollection: {"alps", "britain-and-ireland", "central-asia", "dach", "east-africa", "great-britain",
			"north-africa", "southeast-asia", "us-midwest", "us-northeast", "us-pacific", "us-south", "us-west"},
		ClassTerritory: {"american-oceania", "azores", "canary-islands", "comores", "guernsey-jersey", "ile-de-clipperton", "isle-of-man", "kosovo"},
	}
	for c, want := range cases {
		if got := idsOfClass(c); !slices.Equal(got, want) {
			t.Errorf("class %s = %v, want %v", c, got, want)
		}
	}
	// Countries at the top level are their own continent; countries below a
	// country are listed under the parent's continent.
	for id, want := range map[string][2]string{
		"russia": {"", "russia"}, "antarctica": {"", "antarctica"},
		"guyane": {"france", "europe"}, "us-puerto-rico": {"us", "north-america"},
		"us-us-virgin-islands": {"us", "north-america"},
	} {
		r, ok := RegionByID(id)
		if !ok || r.Class != ClassCountry || r.Parent != want[0] || r.Continent != want[1] {
			t.Errorf("%s = %+v, want country with parent %q, continent %q", id, r, want[0], want[1])
		}
	}
	if r, _ := RegionByID("berlin"); r.Class != ClassSubdivision || r.Parent != "germany" || r.Continent != "europe" {
		t.Errorf("berlin = %+v", r)
	}
	if r, _ := RegionByID("us-alaska"); r.Class != ClassSubdivision || r.UpstreamID != "us/alaska" {
		t.Errorf("us-alaska = %+v", r)
	}
}

func TestCatalogIDsAndStructure(t *testing.T) {
	for _, r := range Regions {
		if !catalogIDPattern.MatchString(r.ID) || strings.HasPrefix(r.ID, "area-") {
			t.Errorf("invalid id %q", r.ID)
		}
		cont, ok := RegionByID(r.Continent)
		if !ok || cont.Parent != "" {
			t.Errorf("%s: continent %q is not a top-level entry", r.ID, r.Continent)
		}
		if r.Parent != "" {
			if _, ok := RegionByID(r.Parent); !ok {
				t.Errorf("%s: unknown parent %q", r.ID, r.Parent)
			}
		}
		if r.Label == "" || r.Name == "" {
			t.Errorf("%s: empty label or name", r.ID)
		}
		if !r.SourceMissing && (r.UpstreamID == "" || r.UpdatesURL == "") {
			t.Errorf("%s: missing upstream id or updates URL", r.ID)
		}
	}
}

func TestCatalogLegacyIDsResolve(t *testing.T) {
	if len(legacyRegionIDs) != 97 {
		t.Fatalf("legacy list has %d ids", len(legacyRegionIDs))
	}
	for i, id := range legacyRegionIDs {
		r, ok := RegionByID(id)
		if !ok {
			t.Errorf("legacy id %q does not resolve", id)
			continue
		}
		if Regions[i].ID != id {
			t.Errorf("Regions[%d] = %q, want legacy order %q", i, Regions[i].ID, id)
		}
		if r.SizeMB <= 0 {
			t.Errorf("%s: no size hint", id)
		}
	}
	// Former labels and bboxes are kept.
	for id, want := range map[string]Region{
		"germany":     {Label: "Deutschland", MinLon: 5.87, MinLat: 47.27, MaxLon: 15.04, MaxLat: 55.06},
		"russia":      {Label: "Russland", MinLon: 27.31, MinLat: 41.19, MaxLon: 180, MaxLat: 81.86},
		"us-alaska":   {Label: "Alaska", MinLon: -179.15, MinLat: 51.21, MaxLon: -129.98, MaxLat: 71.39},
		"new-zealand": {Label: "Neuseeland", MinLon: 166.43, MinLat: -47.29, MaxLon: 178.58, MaxLat: -34.39},
	} {
		r, _ := RegionByID(id)
		if r.Label != want.Label || r.MinLon != want.MinLon || r.MinLat != want.MinLat ||
			r.MaxLon != want.MaxLon || r.MaxLat != want.MaxLat {
			t.Errorf("%s = %+v, want former values %+v", id, r, want)
		}
	}
	// Former entries take the current upstream URLs.
	if r, _ := RegionByID("us-northeast"); r.URL != "https://download.geofabrik.de/north-america/us-northeast/us-northeast-latest.osm.pbf" {
		t.Errorf("us-northeast URL = %s", r.URL)
	}
}

// regionsWithoutSize returns the ids of the regions that have no size hint.
func regionsWithoutSize(regions []Region) []string {
	var ids []string
	for _, r := range regions {
		if r.SizeMB <= 0 {
			ids = append(ids, r.ID)
		}
	}
	return ids
}

// Every catalogue entry has a size hint, also one whose source is missing.
func TestCatalogEveryEntryHasSize(t *testing.T) {
	if len(Regions) < 500 {
		t.Fatalf("catalogue has %d entries", len(Regions))
	}
	if ids := regionsWithoutSize(Regions); len(ids) > 0 {
		t.Errorf("%d entries without a size hint: %v", len(ids), ids)
	}
	// The check reports an entry without a size.
	sample := []Region{{ID: "sample-sized", SizeMB: 1}, {ID: "sample-unsized"}, {ID: "sample-negative", SizeMB: -1}}
	if ids := regionsWithoutSize(sample); !slices.Equal(ids, []string{"sample-unsized", "sample-negative"}) {
		t.Errorf("entries without a size = %v, want the two sample entries", ids)
	}
}

// The size hints are the fallback of the space estimate when the size of a
// source file cannot be requested, so a hint far below the file is worse
// than none. Source files grow over time: the anchors are lower bounds.
func TestCatalogSizeHints(t *testing.T) {
	for id, minMB := range map[string]int{
		"europe":      30000,
		"germany":     4000,
		"france":      4000,
		"russia":      3500,
		"austria":     700,
		"slovenia":    300,
		"new-zealand": 300,
		"us-alaska":   100,
	} {
		if r, ok := RegionByID(id); !ok || r.SizeMB < minMB {
			t.Errorf("%s: size hint %d MiB, want at least %d", id, r.SizeMB, minMB)
		}
	}
	// Two former hints were many times too large.
	for id, maxMB := range map[string]int{"russia": 20000, "china": 6000} {
		if r, ok := RegionByID(id); !ok || r.SizeMB > maxMB {
			t.Errorf("%s: size hint %d MiB, want at most %d", id, r.SizeMB, maxMB)
		}
	}
	// An entry is at least as large as each of its parts.
	pairs := 0
	for _, r := range Regions {
		if r.SizeMB <= 0 {
			continue
		}
		id := r.Parent
		for range Regions { // bounded: a parent cycle must not hang the test
			p, ok := RegionByID(id)
			if !ok {
				break
			}
			if p.SizeMB > 0 {
				pairs++
				if p.SizeMB < r.SizeMB {
					t.Errorf("%s (%d MiB) is larger than %s (%d MiB), which contains it", r.ID, r.SizeMB, p.ID, p.SizeMB)
				}
			}
			id = p.Parent
		}
	}
	if pairs < 400 {
		t.Fatalf("compared %d pairs", pairs)
	}
}

func TestCatalogAliases(t *testing.T) {
	for id, upstream := range map[string]string{
		"ireland":         "ireland-and-northern-ireland",
		"north-macedonia": "macedonia",
		"southeast-asia":  "sea",
		"south-africa":    "south-africa-and-lesotho",
	} {
		r, ok := RegionByID(id)
		if !ok || r.UpstreamID != upstream || !strings.Contains(r.URL, "/"+upstream+"-latest.osm.pbf") {
			t.Errorf("%s = %+v, want upstream %s", id, r, upstream)
		}
		// The renamed entry is offered under the former id only.
		if _, ok := RegionByID(upstream); ok {
			t.Errorf("%s is offered twice (also as %s)", upstream, id)
		}
		if _, ok := RegionPolygon(id); !ok {
			t.Errorf("%s has no polygon", id)
		}
	}
	// south-africa keeps its former content (with Lesotho) as a country.
	if r, _ := RegionByID("south-africa"); r.Class != ClassCountry || !slices.Equal(r.ISO, []string{"ZA"}) {
		t.Errorf("south-africa = %+v, want country ZA", r)
	}
}

func TestCatalogSourceMissing(t *testing.T) {
	var got []string
	for _, r := range Regions {
		if r.SourceMissing {
			got = append(got, r.ID)
			if _, ok := RegionPolygon(r.ID); ok {
				t.Errorf("%s: source-missing entry has a polygon", r.ID)
			}
			if r.UpdatesURL != "" {
				t.Errorf("%s: source-missing entry has an updates URL", r.ID)
			}
		}
	}
	if want := []string{"san-marino", "central-asia", "east-africa", "north-africa"}; !slices.Equal(got, want) {
		t.Errorf("source-missing = %v, want %v", got, want)
	}
}

func TestCatalogBBoxes(t *testing.T) {
	for _, r := range Regions {
		w := r.MaxLon - r.MinLon
		if r.MinLon < -180 || r.MaxLon > 180 || w <= 0 || r.MinLat < -90 || r.MaxLat > 90 || r.MaxLat <= r.MinLat {
			t.Errorf("%s: invalid bbox %v %v %v %v", r.ID, r.MinLon, r.MinLat, r.MaxLon, r.MaxLat)
		}
		// Only the polar cap spans all longitudes; antimeridian entries keep
		// the side with the larger area.
		if w > 180 && r.ID != "antarctica" {
			t.Errorf("%s: bbox %.2f° wide", r.ID, w)
		}
	}
	for id, side := range map[string]int{
		"asia": 1, "far-eastern-fed-district": 1, "fiji": 1, "north-america": -1, "us": -1,
		"us-pacific": -1, "australia-oceania": 1, "tuvalu": 1,
	} {
		r, _ := RegionByID(id)
		if mid := (r.MinLon + r.MaxLon) / 2; mid*float64(side) <= 0 {
			t.Errorf("%s: bbox %v..%v on the wrong side of the antimeridian", id, r.MinLon, r.MaxLon)
		}
	}
}

func TestCatalogPolygons(t *testing.T) {
	for _, r := range Regions {
		if r.SourceMissing {
			continue
		}
		raw, ok := RegionPolygon(r.ID)
		if !ok {
			t.Errorf("%s: no polygon", r.ID)
			continue
		}
		var g struct {
			Type        string           `json:"type"`
			Coordinates [][][][2]float64 `json:"coordinates"`
		}
		if err := json.Unmarshal(raw, &g); err != nil || g.Type != "MultiPolygon" || len(g.Coordinates) == 0 {
			t.Errorf("%s: invalid polygon (%v)", r.ID, err)
			continue
		}
		for _, poly := range g.Coordinates {
			for _, ring := range poly {
				if len(ring) < 4 || ring[0] != ring[len(ring)-1] {
					t.Errorf("%s: ring with %d points or not closed", r.ID, len(ring))
				}
			}
		}
	}
	if _, ok := RegionPolygon("no-such-region"); ok {
		t.Error("polygon for an unknown id")
	}
}

func TestRegionISO(t *testing.T) {
	for id, want := range map[string]string{"germany": "DE", "ireland": "IE", "south-africa": "ZA", "san-marino": "SM"} {
		if got, ok := RegionISO(id); !ok || got != want {
			t.Errorf("RegionISO(%s) = %q, %v; want %q", id, got, ok, want)
		}
	}
	for _, id := range []string{"gcc-states", "berlin", "europe", "alps", "no-such-region"} {
		if got, ok := RegionISO(id); ok {
			t.Errorf("RegionISO(%s) = %q, want none", id, got)
		}
	}
}

func TestRegionByIDReturnsCopy(t *testing.T) {
	r, _ := RegionByID("germany")
	r.ISO[0] = "XX"
	if again, _ := RegionByID("germany"); again.ISO[0] != "DE" {
		t.Fatal("RegionByID shares the ISO slice with the catalogue")
	}
}

func TestCatalogHostsIncludeUpdates(t *testing.T) {
	c := NewDownloadClient()
	for _, r := range Regions {
		if !c.Allowed(r.URL) {
			t.Errorf("%s: download URL %s not allowed", r.ID, r.URL)
		}
		if r.UpdatesURL != "" && !c.Allowed(r.UpdatesURL+"/state.txt") {
			t.Errorf("%s: updates URL %s not allowed", r.ID, r.UpdatesURL)
		}
	}
}

func TestLoadCatalogRejectsBrokenInput(t *testing.T) {
	entry := `{"id":"x","name":"X","label":"X","continent":"x","class":"continent","pbf_url":"https://h/x.osm.pbf","bbox":[0,0,1,1],"polygon":{"type":"MultiPolygon","coordinates":[]}}`
	meta := func(files, order string) *fstest.MapFile {
		return &fstest.MapFile{Data: []byte(`{"files":[` + files + `],"order":[` + order + `]}`)}
	}
	ok := fstest.MapFS{"meta.json": meta(`"x.json"`, `"x"`), "x.json": {Data: []byte("[" + entry + "]")}}
	if _, _, _, err := loadCatalog(ok); err != nil {
		t.Fatalf("valid catalogue: %v", err)
	}
	cases := map[string]fstest.MapFS{
		"no meta":        {"x.json": ok["x.json"]},
		"unlisted file":  {"meta.json": ok["meta.json"], "x.json": ok["x.json"], "y.json": {Data: []byte("[]")}},
		"missing file":   {"meta.json": meta(`"x.json","y.json"`, `"x"`), "x.json": ok["x.json"]},
		"order mismatch": {"meta.json": meta(`"x.json"`, `"x","y"`), "x.json": ok["x.json"]},
		"unknown order":  {"meta.json": meta(`"x.json"`, `"y"`), "x.json": ok["x.json"]},
		"bad class":      {"meta.json": ok["meta.json"], "x.json": {Data: []byte("[" + strings.Replace(entry, `"class":"continent"`, `"class":"planet"`, 1) + "]")}},
		"no polygon":     {"meta.json": ok["meta.json"], "x.json": {Data: []byte(`[{"id":"x","name":"X","label":"X","continent":"x","class":"continent","pbf_url":"https://h/x.osm.pbf","bbox":[0,0,1,1]}]`)}},
		"bad bbox":       {"meta.json": ok["meta.json"], "x.json": {Data: []byte("[" + strings.Replace(entry, "[0,0,1,1]", "[1,0,0,1]", 1) + "]")}},
		"unknown parent": {"meta.json": ok["meta.json"], "x.json": {Data: []byte("[" + strings.Replace(entry, `"label"`, `"parent":"y","label"`, 1) + "]")}},
	}
	for name, fsys := range cases {
		if _, _, _, err := loadCatalog(fsys); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
}
