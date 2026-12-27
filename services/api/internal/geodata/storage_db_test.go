package geodata

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// fakeProbe puts every directory on one file system with free bytes.
func fakeProbe(free int64) tasks.FSProbe {
	return func(string) (tasks.FSStat, error) {
		return tasks.FSStat{Dev: 7, Free: free, Total: 1000 * 4096, Counters: [6]uint64{1000, 0, 0, 0, 0, 4096}}, nil
	}
}

func TestStorage_Summary(t *testing.T) {
	tx := adoptTestTx(t)
	ctx := context.Background()
	d := inventoryTestDirs(t)
	writeGridFile(t, filepath.Join(d.DEM, "glo30", "N47E009.hgt"), 100)
	writeGridFile(t, filepath.Join(d.DEM, "glo30", "N48E009.hgt"), 50)
	writeGridFile(t, filepath.Join(d.Routing, "tile_47_9.bin"), 10)
	inv, err := ScanInventory(d, ScanScope{})
	if err != nil {
		t.Fatal(err)
	}
	if err := RecordInventory(ctx, tx, inv, OriginAdopted); err != nil {
		t.Fatal(err)
	}
	if err := UpsertSource(ctx, tx, Source{ID: "st-a", PBFURL: "u", State: SourcePresent, SizeBytes: new(int64(1000))}); err != nil {
		t.Fatal(err)
	}
	if err := UpsertSource(ctx, tx, Source{ID: "st-b", PBFURL: "u", State: SourceKnown, SizeBytes: new(int64(9000))}); err != nil {
		t.Fatal(err)
	}
	var before int64
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM osm_pois WHERE source_region IS NULL`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	insertPOI(t, tx, "x", 9_200_001, 1, 1)
	if _, err := tx.Exec(ctx, `UPDATE osm_pois SET source_region = NULL WHERE osm_id = 9200001`); err != nil {
		t.Fatal(err)
	}
	sum, err := Storage(ctx, tx, Volumes{Dirs: d, Probe: fakeProbe(123)})
	if err != nil {
		t.Fatal(err)
	}
	if len(sum.FileSystems) != 1 || sum.FileSystems[0].FreeBytes != 123 || sum.FileSystems[0].TotalBytes != 1000*4096 {
		t.Fatalf("file systems = %+v", sum.FileSystems)
	}
	vols := sum.FileSystems[0].Volumes
	if len(vols) != 6 || vols[1] != tasks.DatabaseVolumeLabel {
		t.Fatalf("volumes = %v", vols)
	}
	if sum.Kinds[0] != (StorageKind{Kind: KindDEMCell, Count: 2, Bytes: 150}) || sum.Kinds[2].Count != 1 {
		t.Fatalf("kinds = %+v", sum.Kinds)
	}
	if sum.Sources != (StorageSources{Count: 1, Bytes: 1000}) || sum.Database.OSMBytes <= 0 {
		t.Fatalf("sources %+v database %+v", sum.Sources, sum.Database)
	}
	if sum.UnassignedOSMRows < before+1 {
		t.Fatalf("unassigned rows = %d", sum.UnassignedOSMRows)
	}

	// A file that is gone drops its present row on the next scan.
	inv, err = ScanInventory(Dirs{DEM: d.DEM}, ScanScope{Kinds: []CellKind{KindDEMCell},
		BBox: &BBox{MinLon: 9.1, MinLat: 48.1, MaxLon: 9.9, MaxLat: 48.9}})
	if err != nil {
		t.Fatal(err)
	}
	if len(inv.Cells[KindDEMCell]) != 1 {
		t.Fatalf("bbox scan = %v", inv.Cells)
	}
	inv.Cells[KindDEMCell] = map[string]InventoryCell{} // as if N48E009 were deleted
	if err := RecordInventory(ctx, tx, inv, OriginBuild); err != nil {
		t.Fatal(err)
	}
	dem, err := ListArtifacts(ctx, tx, KindDEMCell, nil)
	if err != nil || len(dem) != 1 || *dem["N47E009"].Origin != OriginAdopted {
		t.Fatalf("dem rows = %v %v", dem, err)
	}
}

// The storage summary counts the rows without source_region of every table
// with that column on every request; each such table needs a plain btree
// index led by the column, or the count turns into a sequential scan.
func TestStorage_SourceRegionTablesAreIndexed(t *testing.T) {
	tx := adoptTestTx(t)
	ctx := context.Background()
	tables, err := sourceRegionTables(ctx, tx)
	if err != nil {
		t.Fatal(err)
	}
	if len(tables) == 0 {
		t.Fatal("no table with source_region")
	}
	for _, table := range tables {
		var ok bool
		if err := tx.QueryRow(ctx, `
			SELECT EXISTS (
			    SELECT 1 FROM pg_index i
			      JOIN pg_class t ON t.oid = i.indrelid
			      JOIN pg_namespace n ON n.oid = t.relnamespace
			      JOIN pg_class ic ON ic.oid = i.indexrelid
			      JOIN pg_am am ON am.oid = ic.relam
			      JOIN pg_attribute a ON a.attrelid = t.oid AND a.attnum = i.indkey[0]
			     WHERE n.nspname = 'public' AND t.relname = $1 AND a.attname = 'source_region'
			       AND am.amname = 'btree' AND i.indpred IS NULL)`, table).Scan(&ok); err != nil {
			t.Fatalf("indexes of %s: %v", table, err)
		}
		if !ok {
			t.Errorf("%s has no btree index led by source_region", table)
		}
	}
}

// The summary lists the present cells no area desires and the intermediate
// files of every kind.
func TestStorage_UnassignedAndIntermediate(t *testing.T) {
	tx := adoptTestTx(t)
	ctx := context.Background()
	d := inventoryTestDirs(t)
	writeGridFile(t, filepath.Join(d.Routing, "tile_47_10.bin"), 10) // desired
	writeGridFile(t, filepath.Join(d.Routing, "tile_50_13.bin"), 20) // unassigned
	writeGridFile(t, filepath.Join(d.Routing, "tile_51_14.bin"), 30) // unassigned, same group
	writeGridFile(t, filepath.Join(d.OSM, "orphan-latest.osm.pbf"), 70)
	writeGridFile(t, filepath.Join(d.OSM, "st-used-latest.osm.pbf"), 80)
	inv, err := ScanInventory(d, ScanScope{})
	if err != nil {
		t.Fatal(err)
	}
	if err := RecordInventory(ctx, tx, inv, OriginAdopted); err != nil {
		t.Fatal(err)
	}
	if err := InsertAreaRow(ctx, tx, Area{ID: "st-used", Kind: AreaKindCatalog, Label: "Used",
		BBox: BBox{MinLon: 10.2, MinLat: 47.1, MaxLon: 10.8, MaxLat: 47.9}, SourceIDs: []string{"st-used"},
		Features: []Feature{FeatureOSMData, FeatureElevation, FeatureCoverage, FeatureRoutingBadRouter}, DesiredRev: 1}); err != nil {
		t.Fatal(err)
	}
	sum, err := Storage(ctx, tx, Volumes{Dirs: d, Probe: fakeProbe(1)})
	if err != nil {
		t.Fatal(err)
	}
	tiles := unassignedOf(t, sum.Unassigned, KindRoutingTile)
	if len(tiles) != 1 || !slices.Equal(tiles[0].Cells, []string{"50_13", "51_14"}) || tiles[0].Bytes != 50 ||
		!tiles[0].Adopted || tiles[0].BBox != (BBox{MinLon: 13, MinLat: 50, MaxLon: 15, MaxLat: 52}) {
		t.Fatalf("unassigned tiles = %+v", tiles)
	}
	if len(sum.Intermediate) != len(AllIntermediateKinds) {
		t.Fatalf("intermediate = %+v", sum.Intermediate)
	}
	src := sum.Intermediate[0]
	if src != (StorageIntermediate{Kind: IntermediateSource, Count: 1, Bytes: 70, Deletable: true}) {
		t.Fatalf("intermediate sources = %+v", src)
	}
	b, err := json.Marshal(sum)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"unassigned":[{"kind":"dem_cell","groups":[]}`,
		`{"cells":["50_13","51_14"],"bytes":50,"adopted":true,"bbox":{"min_lon":13,"min_lat":50,"max_lon":15,"max_lat":52},` +
			`"cleanup_requested":[],"cleanup_requested_at":null}`,
		`"intermediate":[{"kind":"source","count":1,"bytes":70,"deletable":true,"cleanup_request":null}`} {
		if !strings.Contains(string(b), key) {
			t.Fatalf("JSON lacks %s: %s", key, b)
		}
	}
}

// The inventory pass records files outside every area, runs only after the
// adoption, and at most once per interval when throttled.
func TestInventoryPass_Throttle(t *testing.T) {
	tx := adoptTestTx(t)
	freeGeodataSlot(t, tx)
	ctx := context.Background()
	d := inventoryTestDirs(t)
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	p := NewInventoryPass(tx, d)
	p.Now = func() time.Time { return now }
	rows := func() map[string]Artifact {
		t.Helper()
		m, err := ListArtifacts(ctx, tx, KindRoutingTile, nil)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	writeGridFile(t, filepath.Join(d.Routing, "tile_10_20.bin"), 10)

	// Before the adoption nothing is recorded and the throttle stays open.
	if ran, err := p.RunIfDue(ctx); err != nil || ran {
		t.Fatalf("before adoption = %v %v", ran, err)
	}
	if len(rows()) != 0 {
		t.Fatal("recorded before the adoption")
	}
	if err := MarkAdopted(ctx, tx, AdoptionVersion); err != nil {
		t.Fatal(err)
	}
	if ran, err := p.RunIfDue(ctx); err != nil || !ran {
		t.Fatalf("first pass = %v %v", ran, err)
	}
	r := rows()["10_20"]
	if r.State != ArtifactPresent || r.Origin == nil || *r.Origin != OriginBuild || *r.SizeBytes != 10 {
		t.Fatalf("row = %+v", r)
	}

	// Within the interval the throttled pass does not see a new file.
	writeGridFile(t, filepath.Join(d.Routing, "tile_10_21.bin"), 10)
	now = now.Add(InventoryPassInterval - time.Second)
	if ran, err := p.RunIfDue(ctx); err != nil || ran {
		t.Fatalf("within interval = %v %v", ran, err)
	}
	if _, ok := rows()["10_21"]; ok {
		t.Fatal("throttled pass ran")
	}
	// After it, it does.
	now = now.Add(time.Second)
	if ran, err := p.RunIfDue(ctx); err != nil || !ran {
		t.Fatalf("after interval = %v %v", ran, err)
	}
	if _, ok := rows()["10_21"]; !ok {
		t.Fatal("new file not recorded")
	}

	// Run ignores the throttle and restarts it; a file that is gone loses
	// its present row.
	if err := os.Remove(filepath.Join(d.Routing, "tile_10_20.bin")); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Second)
	if ran, err := p.Run(ctx); err != nil || !ran {
		t.Fatalf("run = %v %v", ran, err)
	}
	if _, ok := rows()["10_20"]; ok {
		t.Fatal("row of a deleted file kept")
	}
	now = now.Add(time.Minute)
	if ran, err := p.RunIfDue(ctx); err != nil || ran {
		t.Fatalf("after run = %v %v", ran, err)
	}

	// Rows of the adoption keep their origin; an elevation cell new to the
	// table gets origin download.
	writeGridFile(t, filepath.Join(d.DEM, "glo30", "N10E020.hgt"), 5)
	if _, err := tx.Exec(ctx, `UPDATE geo_artifacts SET origin = 'adopted' WHERE kind = 'routing_tile'`); err != nil {
		t.Fatal(err)
	}
	if err := RecordFullInventory(ctx, tx, d); err != nil {
		t.Fatal(err)
	}
	if o := rows()["10_21"].Origin; o == nil || *o != OriginAdopted {
		t.Fatalf("adopted origin lost: %v", o)
	}
	dem, err := ListArtifacts(ctx, tx, KindDEMCell, nil)
	if err != nil || dem["N10E020"].Origin == nil || *dem["N10E020"].Origin != OriginDownload {
		t.Fatalf("dem rows = %+v %v", dem, err)
	}
}

func TestStorageUnknownRouteSources(t *testing.T) {
	tx := adoptTestTx(t)
	ctx := t.Context()
	volumes := Volumes{Dirs: inventoryTestDirs(t), Probe: fakeProbe(123)}
	before, err := Storage(ctx, tx, volumes)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO osm_routes(osm_id,route,geom,source_region)
		SELECT i,'foot',ST_GeomFromText('MULTILINESTRING((1 1,1 2))',4326),''
		FROM generate_series(810001,810002)i;
		INSERT INTO osm_route_members(route_osm_id,way_osm_id,source_region) VALUES (810001,1,''),(810002,2,'');
		INSERT INTO osm_route_regions VALUES (810001,'owned')`); err != nil {
		t.Fatal(err)
	}
	after, err := Storage(ctx, tx, volumes)
	if err != nil {
		t.Fatal(err)
	}
	if n := after.UnassignedOSMRows - before.UnassignedOSMRows; n != 2 {
		t.Fatalf("unassigned rows %d, want one route and its member", n)
	}
}
