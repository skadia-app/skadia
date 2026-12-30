package geodata

import (
	"context"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/osm"
	"github.com/skadia-app/skadia/services/api/internal/osm/osmtables"
)

// adoptTestTx returns a transaction that is rolled back when the test ends,
// with no legacy regions, no geodata rows and no adoption marker.
func adoptTestTx(t *testing.T) pgx.Tx {
	t.Helper()
	pool := testdb.Open(t)
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	for _, sql := range []string{
		`DELETE FROM geo_areas`, `DELETE FROM geo_sources`, `DELETE FROM geo_artifacts`,
		`DELETE FROM osm_import_regions`,
		`DELETE FROM server_settings WHERE key = 'geodata.adopted'`,
	} {
		if _, err := tx.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	return tx
}

var adoptDataDate = time.Date(2026, 4, 21, 0, 30, 0, 0, time.UTC)

// insertLegacyRegion writes an osm_import_regions row as the old import did.
func insertLegacyRegion(t *testing.T, tx pgx.Tx, id, status string, seq int) {
	t.Helper()
	cats := AllCategories()[:26]
	if _, err := tx.Exec(context.Background(), `
		INSERT INTO osm_import_regions (region_id, label, continent, categories, status, replication_url,
		                                last_sequence_number, data_date, imported_at, last_updated_at, pbf_size_bytes,
		                                import_duration_s)
		VALUES ($1, $1, 'Europa', $2, $3, 'https://example.invalid/' || $1 || '-updates', $4, $5, $6, $7, 1048576, 20)`,
		id, cats, status, seq, adoptDataDate, adoptDataDate.Add(time.Hour), adoptDataDate.Add(2*time.Hour)); err != nil {
		t.Fatalf("insert region %s: %v", id, err)
	}
}

func insertPOI(t *testing.T, tx pgx.Tx, region string, osmID int64, lon, lat float64) {
	t.Helper()
	if _, err := tx.Exec(context.Background(), `
		INSERT INTO osm_pois (osm_id, category, type, geom, source_region, osm_type)
		VALUES ($1, 'summit', 'peak', ST_SetSRID(ST_MakePoint($2, $3), 4326), $4, 'N')`,
		osmID, lon, lat, region); err != nil {
		t.Fatalf("insert poi: %v", err)
	}
}

func insertWayRegion(t *testing.T, tx pgx.Tx, region string, osmID int64) {
	t.Helper()
	if _, err := tx.Exec(context.Background(), `INSERT INTO osm_way_regions (osm_id, region_id) VALUES ($1, $2)`,
		osmID, region); err != nil {
		t.Fatalf("insert way region: %v", err)
	}
}

// adoptFixture builds an installation modelled on a typical instance:
// a complete small region, partial grids, a failed region with data, a
// region with ways only, a region that requires features it lacks, an unknown
// region with a single POI, an unknown region and a catalogue region
// without rows.
func adoptFixture(t *testing.T, tx pgx.Tx) Dirs {
	t.Helper()
	d := inventoryTestDirs(t)
	// liechtenstein: everything present, source file on disk.
	writeGridFile(t, filepath.Join(d.OSM, "liechtenstein-latest.osm.pbf"), 1234)
	writeGridFile(t, filepath.Join(d.DEM, "glo30", "N47E009.hgt"), 100)
	writeGridFile(t, filepath.Join(d.Routing, "tile_47_9.bin"), 200)
	writeCoverageCell(t, d, "47_9", CoverageLayers)
	writeGridFile(t, filepath.Join(d.BRouter, "E5_N45.rd5"), 50) // also covers luxembourg
	// luxembourg (2×2 cells): elevation 2/4, tiles 1/4, coverage 2/4.
	writeGridFile(t, filepath.Join(d.DEM, "glo30", "N49E005.hgt"), 100)
	writeGridFile(t, filepath.Join(d.DEM, "glo30", "N50E006.hgt"), 100)
	writeGridFile(t, filepath.Join(d.Routing, "tile_49_5.bin"), 200)
	writeCoverageCell(t, d, "49_5", CoverageLayers)
	writeCoverageCell(t, d, "49_6", CoverageLayers)
	// slovenia (2×4 cells): tiles 4/8, nothing else → requirements added.
	for _, c := range []string{"45_13", "45_14", "46_15", "46_16"} {
		writeGridFile(t, filepath.Join(d.Routing, "tile_"+c+".bin"), 200)
	}
	// A cell outside every region is recorded too.
	writeGridFile(t, filepath.Join(d.DEM, "glo30", "S10W071.hgt"), 100)

	insertLegacyRegion(t, tx, "liechtenstein", "imported", 4758)
	insertLegacyRegion(t, tx, "luxembourg", "imported", 4760)
	insertLegacyRegion(t, tx, "austria", "failed", 4758)
	insertLegacyRegion(t, tx, "andorra", "imported", 4760)
	insertLegacyRegion(t, tx, "slovenia", "imported", 4760)
	insertLegacyRegion(t, tx, "testland-poi", "imported", 100)
	insertLegacyRegion(t, tx, "testland-empty", "imported", 100)
	insertLegacyRegion(t, tx, "malta", "imported", 4760)

	insertPOI(t, tx, "liechtenstein", 9_100_001, 9.5, 47.1)
	insertPOI(t, tx, "luxembourg", 9_100_002, 6.1, 49.6)
	insertPOI(t, tx, "austria", 9_100_003, 11.0, 47.0)
	insertWayRegion(t, tx, "andorra", 9_100_004)
	insertPOI(t, tx, "slovenia", 9_100_005, 14.5, 46.0)
	insertPOI(t, tx, "testland-poi", 9_100_006, 10.0, 45.0)
	return d
}

func areaByID(t *testing.T, areas []Area, id string) Area {
	t.Helper()
	for _, a := range areas {
		if a.ID == id {
			return a
		}
	}
	t.Fatalf("area %s missing", id)
	return Area{}
}

func TestAdopt_Fixture(t *testing.T) {
	tx := adoptTestTx(t)
	ctx := context.Background()
	d := adoptFixture(t, tx)

	res, err := Adopt(ctx, tx, AdoptEnv{Dirs: d})
	if err != nil {
		t.Fatalf("Adopt: %v", err)
	}
	if res.Already {
		t.Fatal("first adoption reported as done before")
	}
	areas, err := ListAreas(ctx, tx)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, a := range areas {
		ids = append(ids, a.ID)
		if a.Pending() || a.DesiredRev != 1 || a.AppliedRev != 1 || len(a.RequestedOps) != 0 || a.ManualRequestedAt != nil {
			t.Errorf("area %s leaves work: rev %d/%d ops %v refresh %v", a.ID, a.DesiredRev, a.AppliedRev,
				a.RequestedOps, a.RefreshRequestedAt)
		}
		if err := a.BBox.Validate(); err != nil {
			t.Errorf("area %s bbox: %v", a.ID, err)
		}
		if err := CheckRequirements(a.Features); err != nil {
			t.Errorf("area %s: %v", a.ID, err)
		}
		if !a.AutoUpdate || a.Kind != AreaKindCatalog {
			t.Errorf("area %s auto_update %v kind %s", a.ID, a.AutoUpdate, a.Kind)
		}
	}
	wantIDs := []string{"andorra", "austria", "liechtenstein", "luxembourg", "slovenia", "testland-poi"}
	if !slices.Equal(ids, wantIDs) {
		t.Fatalf("areas = %v, want %v", ids, wantIDs)
	}
	skipped := map[string]string{}
	for _, s := range res.Adoption.Skipped {
		skipped[s.RegionID] = s.Reason
	}
	if skipped["testland-empty"] != SkipNoRows || skipped["malta"] != SkipNoFeatures || len(skipped) != 2 {
		t.Fatalf("skipped = %v", skipped)
	}

	// Adoption never creates an offline map: every feature but offline_map.
	wantFeatures := map[string][]Feature{
		"liechtenstein": {FeatureOSMData, FeatureElevation, FeatureRoutingBRouter, FeatureRoutingBadRouter, FeatureCoverage},
		"luxembourg":    {FeatureOSMData, FeatureElevation, FeatureRoutingBRouter, FeatureCoverage},
		"austria":       {FeatureOSMData},
		"andorra":       {FeatureOSMData},
		"slovenia":      {FeatureOSMData, FeatureElevation, FeatureRoutingBadRouter, FeatureCoverage},
		"testland-poi":  {FeatureOSMData},
	}
	for id, fs := range wantFeatures {
		if a := areaByID(t, areas, id); !slices.Equal(a.Features, fs) {
			t.Errorf("%s features = %v, want %v", id, a.Features, fs)
		}
	}

	li := areaByID(t, areas, "liechtenstein")
	if li.Label != "Liechtenstein" || li.BBox != (BBox{MinLon: 9.47, MinLat: 47.05, MaxLon: 9.64, MaxLat: 47.27}) {
		t.Errorf("liechtenstein label/bbox = %q %+v", li.Label, li.BBox)
	}
	if li.OSMGeneration != 1 || li.EnrichedGeneration != 1 || li.LastError != nil {
		t.Errorf("liechtenstein generations %d/%d error %v", li.OSMGeneration, li.EnrichedGeneration, li.LastError)
	}
	if li.DerivedGeneration[FeatureCoverage] != 1 || li.DerivedGeneration[FeatureRoutingBadRouter] != 1 {
		t.Errorf("derived = %v", li.DerivedGeneration)
	}
	if len(li.Categories) != 26 || !slices.Equal(li.SourceIDs, []string{"liechtenstein"}) {
		t.Errorf("categories %d sources %v", len(li.Categories), li.SourceIDs)
	}
	if li.OSMSourceTimestamp == nil || !li.OSMSourceTimestamp.Equal(adoptDataDate) {
		t.Errorf("source timestamp = %v", li.OSMSourceTimestamp)
	}

	at := areaByID(t, areas, "austria")
	if at.LastError == nil || at.LastError.Code != CodeFailedBeforeAdoption || at.LastError.Step != "osm_import" {
		t.Errorf("austria error = %+v", at.LastError)
	}
	if at.NextAttemptAt != nil || at.OSMGeneration != 1 {
		t.Errorf("austria next attempt %v generation %d", at.NextAttemptAt, at.OSMGeneration)
	}

	tp := areaByID(t, areas, "testland-poi")
	if tp.Label != "testland-poi" || tp.BBox.MaxLon-tp.BBox.MinLon < minUnknownExtent-1e-9 ||
		tp.BBox.MaxLat-tp.BBox.MinLat < minUnknownExtent-1e-9 ||
		!tp.BBox.Intersects(BBox{MinLon: 9.99, MinLat: 44.99, MaxLon: 10.01, MaxLat: 45.01}) {
		t.Errorf("unknown region area = %q %+v", tp.Label, tp.BBox)
	}

	// Sources: one per legacy row; present with the file size, else known.
	srcs, err := ListSources(ctx, tx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(srcs) != 8 {
		t.Fatalf("sources = %d", len(srcs))
	}
	for _, s := range srcs {
		imp := areaByIDOrZero(areas, s.ID).OSMImportedSources[s.ID]
		switch s.ID {
		case "liechtenstein":
			if s.State != SourcePresent || s.SizeBytes == nil || *s.SizeBytes != 1234 || s.SizeCheckedAt == nil {
				t.Errorf("liechtenstein source = %+v", s)
			}
			if s.Sequence == nil || *s.Sequence != 4758 || imp.Sequence == nil || *imp.Sequence != 4758 ||
				!imp.SourceTimestamp.Equal(*s.SourceTimestamp) {
				t.Errorf("sequence %v imported %+v", s.Sequence, imp)
			}
			if s.PatchedAt == nil || !s.PatchedAt.Equal(adoptDataDate.Add(2*time.Hour)) {
				t.Errorf("patched_at = %v", s.PatchedAt)
			}
			if s.PBFURL == "" || s.ReplicationURL == nil {
				t.Errorf("urls = %q %v", s.PBFURL, s.ReplicationURL)
			}
		case "luxembourg":
			// An adopted area without its file takes the size hint of the catalogue.
			cat, _ := osm.RegionByID("luxembourg")
			if s.State != SourceKnown || cat.SizeMB <= 0 || s.SizeBytes == nil || *s.SizeBytes != int64(cat.SizeMB)<<20 {
				t.Errorf("luxembourg source = %+v", s)
			}
		}
	}

	// Cells: every file found, origin adopted.
	dem, err := ListArtifacts(ctx, tx, KindDEMCell, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(dem) != 4 || dem["S10W071"].Origin == nil || *dem["S10W071"].Origin != OriginAdopted {
		t.Fatalf("dem artifacts = %v", dem)
	}
	if v, ok, _ := ReadAdopted(ctx, tx); !ok || v != AdoptionVersion {
		t.Fatalf("marker = %q %v", v, ok)
	}

	// A second run finds the marker and writes nothing.
	res, err = Adopt(ctx, tx, AdoptEnv{Dirs: d})
	if err != nil || !res.Already {
		t.Fatalf("second Adopt: %+v %v", res.Already, err)
	}
}

func areaByIDOrZero(areas []Area, id string) Area {
	for _, a := range areas {
		if a.ID == id {
			return a
		}
	}
	return Area{}
}

func TestAdopt_PrepareIsReadOnlyAndRestrictsToOffered(t *testing.T) {
	tx := adoptTestTx(t)
	ctx := context.Background()
	d := adoptFixture(t, tx)
	noTiles := func(c string) bool { return c != capabilities.KeyRoutingTiles && c != capabilities.KeyOSMImport }
	ad, err := PrepareAdoption(ctx, tx, AdoptEnv{Dirs: d, Configured: noTiles})
	if err != nil {
		t.Fatal(err)
	}
	var n int
	if err := tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM geo_areas) + (SELECT count(*) FROM geo_sources)
		+ (SELECT count(*) FROM geo_artifacts)`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("prepare wrote %d rows (%v)", n, err)
	}
	sl := areaByID(t, ad.Areas, "slovenia")
	if !slices.Equal(sl.Features, []Feature{FeatureOSMData, FeatureElevation, FeatureCoverage}) {
		t.Fatalf("slovenia features = %v", sl.Features)
	}
	if !slices.Contains(ad.Dropped, AdoptionDrop{AreaID: "slovenia", Feature: FeatureRoutingBadRouter}) {
		t.Fatalf("dropped = %v", ad.Dropped)
	}
	// osm_data stays with the rows although import is not offered.
	if a := areaByID(t, ad.Areas, "andorra"); !slices.Equal(a.Features, []Feature{FeatureOSMData}) {
		t.Fatalf("andorra features = %v", a.Features)
	}
	if c := ad.Cells["luxembourg"][KindDEMCell]; c.Present != 2 || c.Total != 4 {
		t.Fatalf("luxembourg dem cells = %+v", c)
	}
}

func TestAdopt_WriteKeepsExistingRows(t *testing.T) {
	tx := adoptTestTx(t)
	ctx := context.Background()
	d := adoptFixture(t, tx)
	if _, err := CreateArea(ctx, tx, NewArea{
		ID: "liechtenstein", Kind: AreaKindCatalog, Label: "Mine", BBox: BBox{MinLon: 9, MinLat: 47, MaxLon: 10, MaxLat: 48},
		Features: []Feature{FeatureElevation}, AutoUpdate: false,
		Sources: []NewSource{{ID: "liechtenstein", PBFURL: "https://example.invalid/li.osm.pbf"}},
	}, ActionOptions{}); err != nil {
		t.Fatal(err)
	}
	// A row written before the adoption for a region without a file.
	if err := EnsureSource(ctx, tx, "andorra", "https://example.invalid/ad.osm.pbf"); err != nil {
		t.Fatal(err)
	}
	if _, err := Adopt(ctx, tx, AdoptEnv{Dirs: d}); err != nil {
		t.Fatal(err)
	}
	a := mustArea(t, tx, "liechtenstein")
	if a.Label != "Mine" || !slices.Equal(a.Features, []Feature{FeatureElevation}) {
		t.Fatalf("existing area overwritten: %+v", a)
	}
	// The file is on disk: the known row takes the scanned state, so the
	// first run neither downloads nor imports it again.
	s, err := GetSource(ctx, tx, "liechtenstein")
	if err != nil || s.State != SourcePresent || s.SizeBytes == nil || *s.SizeBytes != 1234 ||
		s.Sequence == nil || *s.Sequence != 4758 || s.PatchedAt == nil {
		t.Fatalf("source with a file on disk not upgraded: %+v %v", s, err)
	}
	// Without a file the existing row keeps its state; its URLs follow the
	// catalogue.
	ad, _ := osm.RegionByID("andorra")
	s, err = GetSource(ctx, tx, "andorra")
	if err != nil || s.State != SourceKnown || s.PBFURL != ad.URL || s.Sequence != nil ||
		s.ReplicationURL == nil || *s.ReplicationURL != ad.UpdatesURL {
		t.Fatalf("existing source without a file overwritten: %+v %v", s, err)
	}
}

func TestAdopt_SkipsScanWhenAdopted(t *testing.T) {
	tx := adoptTestTx(t)
	ctx := context.Background()
	if err := MarkAdopted(ctx, tx, AdoptionVersion); err != nil {
		t.Fatal(err)
	}
	// A data directory that cannot be read would fail a scan.
	d := inventoryTestDirs(t)
	writeGridFile(t, d.OSM, 1)
	res, err := Adopt(ctx, tx, AdoptEnv{Dirs: d})
	if err != nil || !res.Already {
		t.Fatalf("adopted installation = %+v %v", res, err)
	}
}

// Older schemas may have a different set of source_region columns.
// Route ownership alone also counts before the first update.
func TestRegionHasRowsLegacySchema(t *testing.T) {
	tx := adoptTestTx(t)
	ctx := t.Context()
	for _, stmt := range []string{
		"ALTER TABLE osm_forests RENAME COLUMN source_region TO old_region",
		"CREATE TABLE public.osm_legacy_feature (source_region text)",
		"INSERT INTO public.osm_legacy_feature VALUES ('legacy')",
		"INSERT INTO osm_route_regions (osm_id, region_id) VALUES (710001, 'routes-only')",
	} {
		if _, err := tx.Exec(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	tables, err := sourceRegionTables(ctx, tx)
	if err != nil {
		t.Fatal(err)
	}
	wantTables := slices.DeleteFunc(osmtables.Names(osmtables.SourceRegion), func(name string) bool {
		return name == "osm_forests"
	})
	wantTables = append(wantTables, "osm_legacy_feature")
	if !slices.Equal(tables, wantTables) {
		t.Errorf("region tables = %v, want %v", tables, wantTables)
	}
	insertWayRegion(t, tx, "ways-only", 710002)
	insertPOI(t, tx, "points", 710003, 1, 1)
	for id, want := range map[string]bool{"points": true, "ways-only": true, "legacy": true, "routes-only": true, "empty": false} {
		if got, err := regionHasRows(ctx, tx, tables, id); err != nil || got != want {
			t.Errorf("regionHasRows(%q) = %v, %v, want %v", id, got, err, want)
		}
	}
}
