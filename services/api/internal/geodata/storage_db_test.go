package geodata

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

func ptr[T any](v T) *T { return &v }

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
	if err := UpsertSource(ctx, tx, Source{ID: "st-a", PBFURL: "u", State: SourcePresent, SizeBytes: ptr(int64(1000))}); err != nil {
		t.Fatal(err)
	}
	if err := UpsertSource(ctx, tx, Source{ID: "st-b", PBFURL: "u", State: SourceKnown, SizeBytes: ptr(int64(9000))}); err != nil {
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
