package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func square(x0, y0, x1, y1 float64) polygon {
	return polygon{ring{{x0, y0}, {x1, y0}, {x1, y1}, {x0, y1}, {x0, y0}}}
}

func TestSimplifyRing(t *testing.T) {
	// A square with near-collinear points on its edges keeps its corners.
	r := ring{{0, 0}, {0.5, 0.001}, {1, 0}, {1, 1}, {0.5, 1.002}, {0, 1}, {0, 0}}
	got, retries, err := simplifyRing(r, simplifyTolerance)
	want := ring{{0, 0}, {1, 0}, {1, 1}, {0, 1}, {0, 0}}
	if err != nil || retries != 0 || !slices.Equal(got, want) {
		t.Fatalf("simplified = %v, %d, %v; want %v", got, retries, err, want)
	}
	// A ring below the tolerance collapses.
	if s, _, err := simplifyRing(ring{{0, 0}, {0.001, 0}, {0.001, 0.001}, {0, 0}}, simplifyTolerance); s != nil || err != nil {
		t.Fatalf("tiny ring = %v, %v; want nil", s, err)
	}
}

func TestSimplifyRingRetriesSelfIntersection(t *testing.T) {
	// An inlet from the top reaches below the straight line of the bottom
	// edge, above its dent at (1, -0.008). At 0.01° the dent is dropped and
	// the inlet's tip crosses the bottom edge; half the tolerance keeps it.
	r := ring{{0, 0}, {1, -0.008}, {2, 0}, {2, 1}, {1.01, 1}, {1, -0.004}, {0.99, 1}, {0, 1}, {0, 0}}
	got, retries, err := simplifyRing(r, simplifyTolerance)
	if err != nil || got == nil || retries == 0 || !ringValid(got) {
		t.Fatalf("simplified = %v, %d, %v", got, retries, err)
	}
	// A ring that is not simple to begin with fails.
	bow := ring{{0, 0}, {2, 2}, {2, 0}, {0, 1}, {0, 0}}
	if _, _, err := simplifyRing(bow, simplifyTolerance); err == nil {
		t.Fatal("want error for a self-intersecting ring")
	}
}

func TestRingValid(t *testing.T) {
	cases := map[string]struct {
		r    ring
		want bool
	}{
		"square":       {ring{{0, 0}, {1, 0}, {1, 1}, {0, 1}, {0, 0}}, true},
		"bow tie":      {ring{{0, 0}, {1, 1}, {1, 0}, {0, 1}, {0, 0}}, false},
		"touching":     {ring{{0, 0}, {2, 0}, {1, 1}, {2, 2}, {0, 2}, {1, 1}, {0, 0}}, false},
		"spike":        {ring{{0, 0}, {1, 0}, {2, 0}, {1, 0}, {1, 1}, {0, 0}}, false},
		"flat":         {ring{{0, 0}, {1, 0}, {2, 0}, {0, 0}}, false},
		"not closed":   {ring{{0, 0}, {1, 0}, {1, 1}, {0, 1}}, false},
		"repeated":     {ring{{0, 0}, {1, 0}, {1, 0}, {1, 1}, {0, 0}}, false},
		"closing fold": {ring{{0, 0}, {1, 0}, {1, 1}, {0, 1}, {0, 2}, {0, 0}}, false},
	}
	for name, c := range cases {
		if got := ringValid(c.r); got != c.want {
			t.Errorf("%s: ringValid = %v, want %v", name, got, c.want)
		}
	}
}

func TestSimplifyDropsCollapsedPolygons(t *testing.T) {
	m := multiPolygon{square(0, 0, 1, 1), square(5, 5, 5.001, 5.001)}
	s, st, err := simplify(m, simplifyTolerance)
	if err != nil || len(s) != 1 || st.Dropped != 1 {
		t.Fatalf("simplified %d polygons, %+v, %v", len(s), st, err)
	}
}

func TestEntryBBoxAntimeridian(t *testing.T) {
	// Larger part east of the antimeridian, small part west of it.
	m := multiPolygon{square(100, 50, 180, 70), square(-180, 60, -170, 65)}
	r := entryBBox(m)
	if r.BBox != (bbox{100, 50, 180, 70}) || len(r.Dropped) != 1 {
		t.Fatalf("bbox = %+v", r)
	}
	// Larger part west.
	m = multiPolygon{square(-180, 50, -130, 70), square(172, 51, 180, 54)}
	if r := entryBBox(m); r.BBox != (bbox{-180, 50, -130, 70}) {
		t.Fatalf("bbox = %+v", r)
	}
	// A polar cap keeps its width.
	if r := entryBBox(multiPolygon{square(-180, -90, 180, -60)}); r.BBox.width() != 360 {
		t.Fatalf("polar cap bbox = %+v", r)
	}
}

// testIndex builds an index document from entries {id, parent, iso, polygon}.
func testIndex(t *testing.T, entries ...testEntry) []byte {
	t.Helper()
	type props struct {
		ID     string            `json:"id"`
		Name   string            `json:"name"`
		Parent string            `json:"parent,omitempty"`
		ISO    []string          `json:"iso3166-1:alpha2,omitempty"`
		URLs   map[string]string `json:"urls"`
	}
	type feature struct {
		Properties props `json:"properties"`
		Geometry   struct {
			Type        string       `json:"type"`
			Coordinates multiPolygon `json:"coordinates"`
		} `json:"geometry"`
	}
	var fs []feature
	for _, e := range entries {
		f := feature{Properties: props{ID: e.id, Name: strings.ToUpper(e.id), Parent: e.parent, ISO: e.iso,
			URLs: map[string]string{"pbf": "https://example.test/" + e.id + "-latest.osm.pbf", "updates": "https://example.test/" + e.id + "/updates"}}}
		f.Geometry.Type = "MultiPolygon"
		f.Geometry.Coordinates = multiPolygon{e.poly}
		fs = append(fs, f)
	}
	data, err := json.Marshal(map[string]any{"features": fs})
	if err != nil {
		t.Fatal(err)
	}
	return data
}

type testEntry struct {
	id, parent string
	iso        []string
	poly       polygon
}

func baseEntries() []testEntry {
	return []testEntry{
		{id: "europe", poly: square(0, 40, 20, 60)},
		{id: "alpland", parent: "europe", iso: []string{"AL"}, poly: square(5, 45, 10, 50)},
		{id: "alpland/north", parent: "alpland", poly: square(5, 47.5, 10, 50)},
		{id: "alpland/south", parent: "alpland", poly: square(5, 45, 10, 47.6)},
		{id: "kosovo", parent: "europe", poly: square(12, 42, 13, 43)},
		{id: "dach", parent: "europe", poly: square(5, 45, 15, 55)},
	}
}

func TestBilingualName(t *testing.T) {
	data := strings.Replace(string(testIndex(t, baseEntries()...)), "ALPLAND/NORTH", "Nørd<br /> (North &amp; West)", 1)
	entries, err := parseIndex([]byte(data))
	if err != nil {
		t.Fatal(err)
	}
	cat, _, err := build(entries, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cat {
		if c.ID == "alpland-north" {
			if c.Name != "Nørd (North & West)" || c.Label != c.Name || c.Parent != "alpland" || c.PBFURL != "https://example.test/alpland/north-latest.osm.pbf" {
				t.Fatalf("bilingual entry = %+v", c)
			}
			return
		}
	}
	t.Fatal("missing subdivision")
}

func TestBuildClassifies(t *testing.T) {
	entries, err := parseIndex(testIndex(t, baseEntries()...))
	if err != nil {
		t.Fatal(err)
	}
	legacyList := []legacy{{ID: "alpland", Label: "Alpenland", BBox: bbox{5, 45, 10, 50}}}
	cat, rep, err := build(entries, legacyList, nil)
	if err != nil {
		t.Fatal(err)
	}
	classes := map[string]string{}
	for _, c := range cat {
		classes[c.ID] = c.Class
	}
	want := map[string]string{
		"alpland": classCountry, "europe": classContinent, "alpland-north": classSubdivision,
		"alpland-south": classSubdivision, "kosovo": classTerritory, "dach": classCollection,
	}
	for id, c := range want {
		if classes[id] != c {
			t.Errorf("%s = %q, want %q", id, classes[id], c)
		}
	}
	if cat[0].ID != "alpland" || cat[0].Label != "Alpenland" {
		t.Errorf("legacy entry first with its values: %+v", cat[0])
	}
	if n := cat[2]; n.ID != "alpland-north" || n.UpstreamID != "alpland/north" || n.Parent != "alpland" || n.Continent != "europe" {
		t.Errorf("subdivision = %+v", n)
	}
	if rep.Classes[classSubdivision] != 2 {
		t.Errorf("report = %+v", rep.Classes)
	}
}

func TestBuildFailures(t *testing.T) {
	cases := map[string]struct {
		entries []testEntry
		legacy  []legacy
		want    string
	}{
		"unclassified": {
			entries: append(baseEntries(), testEntry{id: "somewhere", parent: "europe", poly: square(1, 41, 2, 42)}),
			want:    "matches no class",
		},
		"area prefix": {
			entries: append(baseEntries(), testEntry{id: "area-1", parent: "alpland", poly: square(6, 46, 7, 47)}),
			want:    `starts with "area-"`,
		},
		"invalid id": {
			entries: append(baseEntries(), testEntry{id: "Alp_2", parent: "alpland", poly: square(6, 46, 7, 47)}),
			want:    "does not match",
		},
		"collision": {
			entries: append(baseEntries(), testEntry{id: "alpland-north", parent: "alpland", poly: square(6, 46, 7, 47)}),
			want:    "both map to id",
		},
		"grouping": {
			entries: append(baseEntries(), testEntry{id: "alpland/all", parent: "alpland", poly: square(4.9, 44.9, 10.1, 50.1)}),
			want:    "unlisted groupings",
		},
		"unknown legacy target": {
			entries: baseEntries(),
			legacy:  []legacy{{ID: "gone", Label: "Weg", BBox: bbox{0, 0, 1, 1}}},
			want:    "not in the index",
		},
		"missing exists again": {
			entries: baseEntries(),
			legacy:  []legacy{{ID: "kosovo", Label: "Kosovo", BBox: bbox{0, 0, 1, 1}, Missing: &missing{Class: classTerritory}}},
			want:    "exists upstream again",
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			entries, err := parseIndex(testIndex(t, c.entries...))
			if err == nil {
				_, _, err = build(entries, c.legacy, nil)
			}
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
		})
	}
}

func TestBuildAliasAndMissing(t *testing.T) {
	entries, err := parseIndex(testIndex(t, append(baseEntries(),
		testEntry{id: "alpland-and-more", parent: "europe", iso: []string{"AL", "XA"}, poly: square(5, 44, 11, 50)})...))
	if err != nil {
		t.Fatal(err)
	}
	// "alpland-and-more" is offered under the legacy id "alpland", which
	// shadows the upstream "alpland" entry; its children point to the alias.
	legacyList := []legacy{
		{ID: "alpland", Label: "Alpenland", BBox: bbox{5, 44, 11, 50}, Target: "alpland-and-more", Class: classCountry, ISO: []string{"AL"}},
		{ID: "old-group", Label: "Alt", BBox: bbox{1, 1, 2, 2}, Missing: &missing{Name: "Old", Parent: "europe", Class: classCollection, URL: "https://example.test/old.osm.pbf"}},
	}
	_, _, err = build(entries, legacyList, nil)
	if err == nil || !strings.Contains(err.Error(), "is not offered") {
		t.Fatalf("children of a shadowed entry: err = %v", err)
	}

	entries, err = parseIndex(testIndex(t,
		testEntry{id: "europe", poly: square(0, 40, 20, 60)},
		testEntry{id: "alpland-and-more", parent: "europe", iso: []string{"AL", "XA"}, poly: square(5, 44, 11, 50)}))
	if err != nil {
		t.Fatal(err)
	}
	legacyList[0].Class = ""
	cat, rep, err := build(entries, legacyList, nil)
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]string, len(cat))
	for i, c := range cat {
		ids[i] = c.ID
	}
	if !slices.Equal(ids, []string{"alpland", "old-group", "europe"}) {
		t.Fatalf("ids = %v", ids)
	}
	if a := cat[0]; a.UpstreamID != "alpland-and-more" || a.Class != classCountry || !slices.Equal(a.ISO, []string{"AL"}) || a.Polygon == nil {
		t.Fatalf("alias = %+v", a)
	}
	if m := cat[1]; !m.SourceMissing || m.Polygon != nil || m.Continent != "europe" {
		t.Fatalf("missing = %+v", m)
	}
	if !slices.Contains(rep.NotOffered, "alpland-and-more (offered as alpland)") {
		t.Fatalf("not offered = %v", rep.NotOffered)
	}
}

func TestBuildISOOverride(t *testing.T) {
	saved, savedTerritories := isoOverrides, territoryIDs
	defer func() { isoOverrides, territoryIDs = saved, savedTerritories }()
	isoOverrides = map[string][]string{"islet": nil, "gone": nil}
	territoryIDs = append(slices.Clone(territoryIDs), "islet")
	// The index gives the islet the code of another entry.
	entries, err := parseIndex(testIndex(t, append(baseEntries(),
		testEntry{id: "islet", parent: "europe", iso: []string{"AL"}, poly: square(18, 41, 18.5, 41.5)})...))
	if err != nil {
		t.Fatal(err)
	}
	cat, rep, err := build(entries, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(cat, func(c catalogEntry) bool { return c.ID == "islet" })
	if i < 0 || cat[i].Class != classTerritory || cat[i].ISO != nil {
		t.Fatalf("islet = %+v", cat)
	}
	if !slices.Equal(rep.UnusedOverrides, []string{"gone"}) {
		t.Fatalf("unused overrides = %v", rep.UnusedOverrides)
	}
}

func TestBuildKeepsVanishedEntries(t *testing.T) {
	entries, err := parseIndex(testIndex(t, baseEntries()...))
	if err != nil {
		t.Fatal(err)
	}
	// The previous catalogue: this run's output plus three entries that
	// vanished upstream since, written and read back like committed files.
	prevCat, _, err := build(entries, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	poly := json.RawMessage(`{"type":"MultiPolygon","coordinates":[[[[1,1],[2,1],[2,2],[1,1]]]]}`)
	prevCat = append(prevCat,
		catalogEntry{ID: "oldland", UpstreamID: "oldland", Name: "Oldland", Label: "Oldland", Parent: "europe",
			Continent: "europe", Class: classCountry, ISO: []string{"XO"}, PBFURL: "https://example.test/oldland-latest.osm.pbf",
			UpdatesURL: "https://example.test/oldland/updates", BBox: bbox{1, 41, 2, 42}, Polygon: poly},
		catalogEntry{ID: "oldland-east", UpstreamID: "oldland/east", Name: "East", Label: "East", Parent: "oldland",
			Continent: "europe", Class: classSubdivision, PBFURL: "https://example.test/oldland/east-latest.osm.pbf",
			UpdatesURL: "https://example.test/oldland/east/updates", BBox: bbox{1.5, 41, 2, 42}, Polygon: poly},
		catalogEntry{ID: "alpland-middle", UpstreamID: "alpland/middle", Name: "Middle", Label: "Middle", Parent: "alpland",
			Continent: "europe", Class: classSubdivision, PBFURL: "https://example.test/alpland/middle-latest.osm.pbf",
			UpdatesURL: "https://example.test/alpland/middle/updates", BBox: bbox{5, 47, 10, 48}, Polygon: poly})
	files, err := encode(prevCat, "2026-01-01")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := writeDir(dir, files); err != nil {
		t.Fatal(err)
	}
	previous, err := readPrevious(dir)
	if err != nil || len(previous) != len(prevCat) {
		t.Fatalf("previous = %d entries, %v", len(previous), err)
	}

	cat, rep, err := build(entries, nil, previous)
	if err != nil {
		t.Fatal(err)
	}
	if len(cat) != len(prevCat) {
		t.Fatalf("catalogue has %d entries, want %d", len(cat), len(prevCat))
	}
	kept := cat[len(cat)-3:]
	for i, want := range prevCat[len(prevCat)-3:] {
		got := kept[i]
		if got.ID != want.ID || got.Name != want.Name || got.Label != want.Label || got.Parent != want.Parent ||
			got.Continent != want.Continent || got.Class != want.Class || !slices.Equal(got.ISO, want.ISO) ||
			got.BBox != want.BBox || got.PBFURL != want.PBFURL {
			t.Errorf("kept %s = %+v, want the previous values", want.ID, got)
		}
		if !got.SourceMissing || got.Polygon != nil || got.UpdatesURL != "" || got.UpstreamID != "" {
			t.Errorf("kept %s = %+v, want source missing without polygon, updates URL or upstream id", want.ID, got)
		}
	}
	if !slices.Equal(rep.SourceMissing, []string{"oldland", "oldland-east", "alpland-middle"}) {
		t.Errorf("source missing = %v", rep.SourceMissing)
	}
	if rep.Classes[classCountry] != 1 || rep.Classes[classSubdivision] != 2 {
		t.Errorf("kept entries counted as offered: %v", rep.Classes)
	}
	// The kept files load: encode accepts them, and a second run keeps them.
	if _, err := encode(cat, "2026-01-02"); err != nil {
		t.Fatal(err)
	}
	again, _, err := build(entries, nil, cat)
	if err != nil || len(again) != len(cat) || !again[len(again)-1].SourceMissing {
		t.Fatalf("second run: %d entries, %v", len(again), err)
	}

	// A kept entry whose parent is in neither catalogue fails.
	orphan := append(slices.Clone(previous), catalogEntry{ID: "lost", Name: "Lost", Label: "Lost", Parent: "nowhere",
		Continent: "europe", Class: classSubdivision, PBFURL: "https://example.test/lost.osm.pbf", BBox: bbox{1, 1, 2, 2}})
	if _, _, err := build(entries, nil, orphan); err == nil || !strings.Contains(err.Error(), "in neither catalogue") {
		t.Fatalf("orphan: err = %v", err)
	}
	// No previous catalogue in an empty directory.
	if p, err := readPrevious(t.TempDir()); p != nil || err != nil {
		t.Fatalf("empty dir: %v %v", p, err)
	}
}

// TestRealIndexEnclaves runs the grouping check on a real index file (set
// GEN_OSM_CATALOG_INDEX to its path): without the enclave list exactly the
// listed pairs fail.
func TestRealIndexEnclaves(t *testing.T) {
	path := os.Getenv("GEN_OSM_CATALOG_INDEX")
	if path == "" {
		t.Skip("GEN_OSM_CATALOG_INDEX not set")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := parseIndex(data)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := build(entries, legacyRegions, nil); err != nil {
		t.Fatal(err)
	}
	saved := enclavePairs
	defer func() { enclavePairs = saved }()
	enclavePairs = nil
	_, _, err = build(entries, legacyRegions, nil)
	if err == nil {
		t.Fatal("want grouping errors without the enclave list")
	}
	for _, p := range saved {
		if !strings.Contains(err.Error(), fmt.Sprintf("%s covers", p[1])) || !strings.Contains(err.Error(), "sibling "+p[0]) {
			t.Errorf("pair %v not reported: %v", p, err)
		}
	}
	if n := strings.Count(err.Error(), "\n  "); n != len(saved) {
		t.Errorf("%d groupings reported, want %d:\n%v", n, len(saved), err)
	}
}

func TestRepairShells(t *testing.T) {
	hole := func(x0, y0, x1, y1 float64) ring { return square(x0, y0, x1, y1)[0] }
	outer := square(0, 0, 10, 10)
	island := square(2, 2, 3, 3)
	lake := polygon{outer[0], hole(5, 5, 8, 8)}
	inLake := square(6, 6, 7, 7)
	far := square(20, 20, 21, 21)

	// A shell inside another is dropped, in either order; a far part stays.
	for _, m := range []multiPolygon{{island, outer, far}, {outer, island, far}} {
		out, nested, err := repairShells(m)
		if err != nil || nested != 1 || len(out) != 2 || out[0][0][0] != outer[0][0] && out[1][0][0] != outer[0][0] {
			t.Fatalf("nested: %v %d %v", out, nested, err)
		}
	}
	// A shell inside a shell inside another: both inner ones go.
	if out, nested, err := repairShells(multiPolygon{square(1, 1, 9, 9), island, outer}); err != nil || nested != 2 || len(out) != 1 {
		t.Fatalf("double nesting: %v %d %v", out, nested, err)
	}
	// An island in a lake is a valid part.
	if out, nested, err := repairShells(multiPolygon{lake, inLake}); err != nil || nested != 0 || len(out) != 2 {
		t.Fatalf("island in lake: %v %d %v", out, nested, err)
	}
	invalid := map[string]multiPolygon{
		"overlap":            {square(0, 0, 2, 2), square(1, 1, 3, 3)},
		"shared corner":      {square(0, 0, 1, 1), square(1, 1, 2, 2)},
		"hole outside":       {polygon{outer[0], hole(12, 12, 13, 13)}},
		"hole touches shell": {polygon{outer[0], hole(0, 2, 3, 3)}},
		"hole in hole":       {polygon{outer[0], hole(1, 1, 9, 9), hole(2, 2, 3, 3)}},
		"nested over a hole": {lake, square(4, 4, 9, 9)},
	}
	for name, m := range invalid {
		if _, _, err := repairShells(m); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
}

// Every polygon of the committed catalogue passes repairShells unchanged:
// the generator would produce the same files from the same index.
func TestCatalogueShellsValid(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("..", "..", "internal", "osm", "catalog", "*.json"))
	if err != nil || len(files) == 0 {
		t.Fatalf("catalogue files: %v %v", files, err)
	}
	n := 0
	for _, f := range files {
		if filepath.Base(f) == metaFile {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var entries []struct {
			ID      string `json:"id"`
			Polygon *struct {
				Coordinates multiPolygon `json:"coordinates"`
			} `json:"polygon"`
		}
		if err := json.Unmarshal(b, &entries); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		for _, e := range entries {
			if e.Polygon == nil {
				continue
			}
			n++
			out, nested, err := repairShells(e.Polygon.Coordinates)
			if err != nil || nested != 0 || len(out) != len(e.Polygon.Coordinates) {
				t.Errorf("%s: %d nested, %v", e.ID, nested, err)
			}
		}
	}
	if n < 500 {
		t.Fatalf("checked %d polygons", n)
	}
}

// A run from an index document to the files: every entry gets its size
// from the list, a second run over its own output changes nothing, and an
// entry that vanished upstream keeps the size the list has for it.
func TestGenerate(t *testing.T) {
	index := testIndex(t, baseEntries()...)
	legacyList := []legacy{{ID: "alpland", Label: "Alpenland", BBox: bbox{5, 45, 10, 50}}}
	sizes := map[string]int{"europe": 900, "alpland": 40, "alpland-north": 25, "alpland-south": 16, "kosovo": 3, "dach": 300}
	const date = "2026-01-01"
	_, _, files, err := generate(index, legacyList, sizes, nil, date)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := writeDir(dir, files); err != nil {
		t.Fatal(err)
	}
	previous, err := readPrevious(dir)
	if err != nil || len(previous) != len(sizes) {
		t.Fatalf("written catalogue = %d entries, %v", len(previous), err)
	}
	for _, c := range previous {
		if c.SizeMB != sizes[c.ID] {
			t.Errorf("%s: size %d in the files, want %d", c.ID, c.SizeMB, sizes[c.ID])
		}
	}
	_, _, again, err := generate(index, legacyList, sizes, previous, date)
	if err != nil || len(again) != len(files) {
		t.Fatalf("second run: %d files, %v", len(again), err)
	}
	for name, want := range files {
		if !bytes.Equal(again[name], want) {
			t.Errorf("second run changes %s", name)
		}
	}

	// kosovo vanishes upstream: the entry stays, with the size of the list
	// and not the one of the previous files.
	var without []testEntry
	for _, e := range baseEntries() {
		if e.id != "kosovo" {
			without = append(without, e)
		}
	}
	sizes["kosovo"] = 4
	cat, _, _, err := generate(testIndex(t, without...), legacyList, sizes, previous, date)
	if err != nil {
		t.Fatal(err)
	}
	if k := cat[len(cat)-1]; k.ID != "kosovo" || !k.SourceMissing || k.SizeMB != 4 {
		t.Errorf("vanished entry = %+v, want kosovo without source and 4 MiB", k)
	}

	// A size for an id the catalogue lacks fails the run.
	sizes["elsewhere"] = 5
	if _, _, _, err := generate(index, legacyList, sizes, nil, date); err == nil || !strings.Contains(err.Error(), "elsewhere: not in the catalogue") {
		t.Errorf("unknown id: err = %v", err)
	}
	// So does an entry without a size, like a new upstream entry.
	delete(sizes, "elsewhere")
	delete(sizes, "dach")
	if _, _, _, err := generate(index, legacyList, sizes, nil, date); err == nil || !strings.Contains(err.Error(), "dach: no size hint") {
		t.Errorf("entry without a size: err = %v", err)
	}
}

// The committed catalogue reads as the previous one of the next run, and
// the last two steps of a run reproduce it byte for byte: the size hints of
// sizes.go applied to its entries and encoded with its date give the
// committed files. The index is not part of this test.
func TestReadPreviousCommittedCatalogue(t *testing.T) {
	dir := filepath.Join("..", "..", "internal", "osm", "catalog")
	prev, err := readPrevious(dir)
	if err != nil || len(prev) < 500 {
		t.Fatalf("previous = %d entries, %v", len(prev), err)
	}
	if prev[0].ID != legacyRegions[0].ID {
		t.Fatalf("first entry %q, want %q", prev[0].ID, legacyRegions[0].ID)
	}
	committed := map[string]int{}
	for i := range prev {
		committed[prev[i].ID] = prev[i].SizeMB
		prev[i].SizeMB = -1 // every size must come from the list
	}
	if err := applySizes(prev, sizeHints); err != nil {
		t.Fatal(err)
	}
	for _, c := range prev {
		if c.SizeMB != committed[c.ID] {
			t.Errorf("%s: committed size %d, size list has %d", c.ID, committed[c.ID], c.SizeMB)
		}
	}
	data, err := os.ReadFile(filepath.Join(dir, metaFile))
	if err != nil {
		t.Fatal(err)
	}
	var meta catalogMeta
	if err := json.Unmarshal(data, &meta); err != nil {
		t.Fatal(err)
	}
	files, err := encode(prev, meta.Generated)
	if err != nil {
		t.Fatal(err)
	}
	onDisk, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil || len(onDisk) != len(files) {
		t.Fatalf("%d committed files, the generator writes %d (%v)", len(onDisk), len(files), err)
	}
	for name, want := range files {
		got, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%s differs from what the generator writes", name)
		}
	}
}

func TestApplySizes(t *testing.T) {
	list := func() []catalogEntry {
		return []catalogEntry{{ID: "testland"}, {ID: "testland-north", SizeMB: 3}, {ID: "oldland", SourceMissing: true}}
	}
	cat := list()
	if err := applySizes(cat, map[string]int{"testland": 40, "testland-north": 12, "oldland": 7}); err != nil {
		t.Fatal(err)
	}
	// The list is the only source: a size the entry carried is replaced.
	if cat[0].SizeMB != 40 || cat[1].SizeMB != 12 || cat[2].SizeMB != 7 {
		t.Errorf("sizes = %d %d %d, want 40 12 7", cat[0].SizeMB, cat[1].SizeMB, cat[2].SizeMB)
	}
	// An entry without a hint fails, also one that carried a size and one
	// without a source.
	err := applySizes(list(), map[string]int{"testland": 40})
	if err == nil {
		t.Fatal("want an error for entries without a size hint")
	}
	for _, want := range []string{"testland-north: no size hint", "oldland: no size hint"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error lacks %q: %v", want, err)
		}
	}
	err = applySizes(list(), map[string]int{"testland": 0, "testland-north": -2, "oldland": 7, "elsewhere": 5})
	if err == nil {
		t.Fatal("want an error for unknown ids and sizes that are not positive")
	}
	for _, want := range []string{"elsewhere: not in the catalogue", "testland: size 0", "testland-north: size -2"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error lacks %q: %v", want, err)
		}
	}
}
