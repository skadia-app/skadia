package offlinemap

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/offlinemap/pmtiles"
)

func decodeTileJSON(t *testing.T, b []byte) map[string]any {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatalf("TileJSON does not decode: %v\n%s", err, b)
	}
	return doc
}

func TestServer_TileJSONManaged(t *testing.T) {
	f := newServerFixture(t)
	b, err := f.s.TileJSON(context.Background(), "https://maps.example.test/api/v1/tiles/")
	if err != nil {
		t.Fatal(err)
	}
	doc := decodeTileJSON(t, b)
	want := map[string]any{
		"tilejson":      "3.0.0",
		"name":          "basemap",
		"scheme":        "xyz",
		"tiles":         []any{"https://maps.example.test/api/v1/tiles/basemap/{z}/{x}/{y}?mr=" + managedRev(1)},
		"minzoom":       float64(0),
		"maxzoom":       float64(8), // highest cell max zoom
		"bounds":        []any{-180.0, -85.05113, 180.0, 85.05113},
		"vector_layers": testMetadata["vector_layers"],
		"attribution":   "test attribution",
		"description":   "test description",
		"version":       "4.13.6",
	}
	if !reflect.DeepEqual(doc, want) {
		t.Fatalf("TileJSON =\n%v\nwant\n%v", doc, want)
	}

	// Without cells the max zoom is the overview's 6.
	f.src.set(testManifest(2, nil))
	f.clock.Advance(11e9)
	b, err = f.s.TileJSON(context.Background(), "http://h/api/v1/tiles")
	if err != nil {
		t.Fatal(err)
	}
	doc = decodeTileJSON(t, b)
	if doc["maxzoom"] != float64(6) || doc["tiles"].([]any)[0] != "http://h/api/v1/tiles/basemap/{z}/{x}/{y}?mr="+managedRev(2) {
		t.Fatalf("overview only: %v", doc)
	}
}

func TestServer_TileJSONLegacy(t *testing.T) {
	f := newServerFixture(t)
	f.src.set(&Manifest{Rev: 0, Cells: map[CellID]Entry{}})
	// A legacy archive with header bounds and zoom range.
	data := legacyArchive(t)
	h, err := pmtiles.DeserializeHeader(data)
	if err != nil {
		t.Fatal(err)
	}
	h.MinLonE7, h.MinLatE7, h.MaxLonE7, h.MaxLatE7 = 57_000_000, 494_000_000, 65_500_000, 502_000_000
	copy(data, pmtiles.SerializeHeader(h))
	if err := os.WriteFile(f.legacy, data, 0o644); err != nil {
		t.Fatal(err)
	}
	info, ok := LegacyArchive(context.Background(), f.legacy[:len(f.legacy)-len(LegacyFileName)-1])
	if !ok {
		t.Fatal("legacy archive invalid")
	}
	b, err := f.s.TileJSON(context.Background(), "http://h/api/v1/tiles")
	if err != nil {
		t.Fatal(err)
	}
	doc := decodeTileJSON(t, b)
	if got := doc["tiles"].([]any)[0]; got != "http://h/api/v1/tiles/basemap/{z}/{x}/{y}?mr="+info.Rev() {
		t.Fatalf("tiles = %v", got)
	}
	if doc["minzoom"] != float64(1) || doc["maxzoom"] != float64(2) {
		t.Fatalf("zoom range = %v..%v, want the header's 1..2", doc["minzoom"], doc["maxzoom"])
	}
	if !reflect.DeepEqual(doc["bounds"], []any{5.7, 49.4, 6.55, 50.2}) {
		t.Fatalf("bounds = %v, want the header's", doc["bounds"])
	}
	if doc["attribution"] != "legacy attribution" || doc["name"] != "basemap" {
		t.Fatalf("metadata fields: %v", doc)
	}
	if _, ok := doc["description"]; ok {
		t.Fatal("description present although the metadata has none")
	}
}

func TestHeaderBoundsWithoutBoundsIsWorld(t *testing.T) {
	if got := headerBounds(pmtiles.HeaderV3{}); got != worldBounds {
		t.Fatalf("headerBounds = %v", got)
	}
}

func TestServer_TileJSONOverviewVanished(t *testing.T) {
	f := newServerFixture(t)
	ctx := context.Background()
	if _, err := f.s.Mode(ctx); err != nil {
		t.Fatal(err)
	}
	f.store.remove(overviewKey(1).String())
	f.clock.Advance(1e9)
	if _, err := f.s.TileJSON(ctx, "http://h/api/v1/tiles"); !errors.Is(err, ErrStoreUnavailable) {
		t.Fatalf("TileJSON with a missing overview: %v, want ErrStoreUnavailable", err)
	}
	// A newer manifest with a published overview is picked up by the reload.
	newOverview := Key{Overview: true, Build: "20261208", Rev: 2}
	f.store.set(newOverview.String(), overviewArchive(t))
	m := testManifest(2, nil)
	m.Overview.Key = newOverview
	f.src.set(m)
	f.clock.Advance(1e9)
	b, err := f.s.TileJSON(ctx, "http://h/api/v1/tiles")
	if err != nil {
		t.Fatal(err)
	}
	if doc := decodeTileJSON(t, b); doc["tiles"].([]any)[0] != "http://h/api/v1/tiles/basemap/{z}/{x}/{y}?mr="+managedRev(2) {
		t.Fatalf("after reload: %v", doc)
	}
}
