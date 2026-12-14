package geodata

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// cleanupReporter records what the cleanup phase reports.
type cleanupReporter struct {
	mu       sync.Mutex
	paused   []bool
	messages []string
	params   []map[string]any
}

func (r *cleanupReporter) SetPhase(string)                 {}
func (r *cleanupReporter) SetTotal(int64)                  {}
func (r *cleanupReporter) SetProgress(int64)               {}
func (r *cleanupReporter) BeginUnit(string, time.Duration) {}
func (r *cleanupReporter) SetMessage(code string, params map[string]any) {
	r.mu.Lock()
	r.messages = append(r.messages, code)
	r.params = append(r.params, params)
	r.mu.Unlock()
}
func (r *cleanupReporter) PauseDiskGuard(p bool) {
	r.mu.Lock()
	r.paused = append(r.paused, p)
	r.mu.Unlock()
}

// Cells far north, where no fixture area lies.
const (
	clTile  = "80_170"
	clTile2 = "80_171"
	clDEM   = "N80E170"
)

func cleanupArea(id string, bbox BBox, features ...Feature) NewArea {
	a := newTestArea(id, features...)
	a.BBox = bbox
	return a
}

func seedCleanupRows(t *testing.T, tx pgx.Tx, rows ...Artifact) {
	t.Helper()
	origin := OriginAdopted
	for i := range rows {
		if rows[i].State == "" {
			rows[i].State = ArtifactPresent
		}
		rows[i].Origin = &origin
	}
	if err := UpsertArtifacts(context.Background(), tx, rows); err != nil {
		t.Fatal(err)
	}
}

func cleanupCode(err error) string {
	if ce, ok := errors.AsType[*CleanupError](err); ok {
		return ce.Code + ":" + ce.Cell
	}
	if err != nil {
		return "other:" + err.Error()
	}
	return ""
}

func TestCleanupDB_ValidateCleanup(t *testing.T) {
	tx := storeTestTx(t)
	ctx := context.Background()
	seedCleanupRows(t, tx,
		Artifact{Kind: KindRoutingTile, Cell: clTile},
		Artifact{Kind: KindRoutingTile, Cell: clTile2, State: ArtifactEmpty},
		Artifact{Kind: KindDEMCell, Cell: clDEM},
	)
	// An elevation area over N80E170 makes that cell desired.
	if _, err := CreateArea(ctx, tx, cleanupArea("cl-dem", BBox{MinLon: 170.2, MinLat: 80.2, MaxLon: 170.8, MaxLat: 80.8}, FeatureElevation),
		ActionOptions{IgnoreDisk: true}); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name  string
		kind  CellKind
		cells []string
		want  string
	}{
		{"valid", KindRoutingTile, []string{clTile, clTile2, clTile}, ""},
		{"empty list", KindRoutingTile, nil, ""},
		{"traversal", KindRoutingTile, []string{clTile, "../80_170"}, "invalid_cell:../80_170"},
		{"absolute", KindRoutingTile, []string{"/etc/passwd"}, "invalid_cell:/etc/passwd"},
		{"encoded separator", KindRoutingTile, []string{"80_170%2F..%2F"}, "invalid_cell:80_170%2F..%2F"},
		{"encoded dots", KindDEMCell, []string{"%2e%2e%2fN80E170"}, "invalid_cell:%2e%2e%2fN80E170"},
		{"backslash", KindRoutingTile, []string{`..\80_170`}, `invalid_cell:..\80_170`},
		{"wildcard", KindRoutingTile, []string{"*"}, "invalid_cell:*"},
		{"glob", KindRoutingTile, []string{"80_17?"}, "invalid_cell:80_17?"},
		{"file name", KindRoutingTile, []string{"tile_80_170.bin"}, "invalid_cell:tile_80_170.bin"},
		{"non-canonical", KindRoutingTile, []string{"080_170"}, "invalid_cell:080_170"},
		{"trailing newline", KindRoutingTile, []string{"80_170\n"}, "invalid_cell:80_170\n"},
		{"id of another kind", KindRoutingTile, []string{clDEM}, "wrong_kind:" + clDEM},
		{"unknown kind", CellKind("osm"), []string{clTile}, "wrong_kind:" + clTile},
		{"landmarks", KindRoutingLandmarks, []string{LandmarksCell}, "wrong_kind:" + LandmarksCell},
		{"missing row", KindRoutingTile, []string{clTile, "80_172"}, "no_row:80_172"},
		{"desired", KindDEMCell, []string{clDEM}, "desired:" + clDEM},
	}
	for _, c := range cases {
		if got := cleanupCode(ValidateCleanup(ctx, tx, c.kind, c.cells)); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}

	// RequestCellCleanup marks only after a successful validation.
	if _, err := RequestCellCleanup(ctx, txDB{tx}, KindRoutingTile, []string{clTile, "80_172"}); cleanupCode(err) != "no_row:80_172" {
		t.Fatalf("RequestCellCleanup = %v", err)
	}
	arts, _ := ListArtifacts(ctx, tx, KindRoutingTile, []string{clTile})
	if arts[clTile].CleanupRequestedAt != nil {
		t.Fatal("a refused request marked a cell")
	}
	n, err := RequestCellCleanup(ctx, txDB{tx}, KindRoutingTile, []string{clTile, clTile2})
	if err != nil || n != 2 {
		t.Fatalf("RequestCellCleanup = %d, %v", n, err)
	}
}

// txDB lets a test transaction act as a DB (a nested Begin is a savepoint).
type txDB struct{ pgx.Tx }

type cleanupFixture struct {
	tx       pgx.Tx
	dirs     Dirs
	sentinel string
	reloads  []ReloadKind
	cl       *Cleanup
}

func newCleanupFixture(t *testing.T) *cleanupFixture {
	t.Helper()
	root := t.TempDir()
	f := &cleanupFixture{
		tx: storeTestTx(t),
		dirs: Dirs{
			OSM: filepath.Join(root, "osm"), DEM: filepath.Join(root, "dem"), BRouter: filepath.Join(root, "segments"),
			Routing: filepath.Join(root, "tiles"), Coverage: filepath.Join(root, "coverage"),
		},
	}
	// Sentinels outside every base directory, with the names of the cells.
	f.sentinel = filepath.Join(root, "tile_"+clTile+".bin")
	writeFile(t, f.sentinel, "outside")
	writeFile(t, filepath.Join(root, clTile+".bin"), "outside")
	writeFile(t, filepath.Join(root, clDEM+".hgt"), "outside")
	for _, d := range []string{f.dirs.OSM, filepath.Join(f.dirs.DEM, "glo30"), f.dirs.BRouter, f.dirs.Routing} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	f.cl = &Cleanup{DB: f.tx, Dirs: f.dirs, Reload: func(_ context.Context, k ReloadKind) error {
		f.reloads = append(f.reloads, k)
		return nil
	}}
	return f
}

func (f *cleanupFixture) coverageFiles(cell string) []string {
	var out []string
	for _, l := range append(slices.Clone(CoverageLayers), "_traffic_populate", "_traffic_industrial") {
		out = append(out, filepath.Join(f.dirs.Coverage, l, cell+".bin"))
	}
	return out
}

func TestCleanupDB_PhaseDeletesEveryLayerAndTheRow(t *testing.T) {
	f := newCleanupFixture(t)
	ctx := context.Background()
	tileFiles := []string{filepath.Join(f.dirs.Routing, "tile_"+clTile+".bin"), filepath.Join(f.dirs.Routing, "tile_"+clTile+".bin.tmp")}
	demFiles := []string{filepath.Join(f.dirs.DEM, "glo30", clDEM+".hgt"), filepath.Join(f.dirs.DEM, "glo30", clDEM+".hgt.aux.xml")}
	segFiles := []string{filepath.Join(f.dirs.BRouter, "E170_N75.rd5")}
	for _, p := range slices.Concat(tileFiles, demFiles, segFiles, f.coverageFiles(clTile), f.coverageFiles(clTile2)) {
		writeFile(t, p, "data")
	}
	neighbour := filepath.Join(f.dirs.Routing, "tile_"+clTile2+".bin")
	writeFile(t, neighbour, "kept")
	seedCleanupRows(t, f.tx,
		Artifact{Kind: KindRoutingTile, Cell: clTile},
		Artifact{Kind: KindRoutingTile, Cell: clTile2},
		Artifact{Kind: KindCoverageTile, Cell: clTile},
		Artifact{Kind: KindCoverageTile, Cell: clTile2},
		Artifact{Kind: KindDEMCell, Cell: clDEM},
		Artifact{Kind: KindBRouterSegment, Cell: "E170_N75"},
		Artifact{Kind: KindBRouterSegment, Cell: "E175_N75", State: ArtifactFailed},
	)
	for kind, cells := range map[CellKind][]string{
		KindRoutingTile: {clTile}, KindCoverageTile: {clTile}, KindDEMCell: {clDEM},
		KindBRouterSegment: {"E170_N75", "E175_N75"},
	} {
		if _, err := RequestCellCleanup(ctx, txDB{f.tx}, kind, cells); err != nil {
			t.Fatalf("request %s: %v", kind, err)
		}
	}

	rep := &cleanupReporter{}
	wrote := map[CellKind]bool{}
	did, err := f.cl.Phase(ctx, rep, wrote)
	if err != nil || !did {
		t.Fatalf("Phase = %v, %v", did, err)
	}
	if !slices.Equal(rep.paused, []bool{true, false}) {
		t.Fatalf("disk guard pauses = %v", rep.paused)
	}
	for _, p := range slices.Concat(tileFiles, demFiles, segFiles, f.coverageFiles(clTile)) {
		mustBeGone(t, p)
	}
	for _, p := range f.coverageFiles(clTile2) {
		mustExist(t, p)
	}
	mustExist(t, neighbour)
	mustExist(t, f.sentinel)
	mustExist(t, filepath.Join(filepath.Dir(f.sentinel), clTile+".bin"))
	mustExist(t, filepath.Join(filepath.Dir(f.sentinel), clDEM+".hgt"))

	for kind, want := range map[CellKind]map[string]bool{
		KindRoutingTile: {clTile: false, clTile2: true}, KindCoverageTile: {clTile: false, clTile2: true},
		KindDEMCell: {clDEM: false}, KindBRouterSegment: {"E170_N75": false, "E175_N75": false},
	} {
		arts, err := ListArtifacts(ctx, f.tx, kind, nil)
		if err != nil {
			t.Fatal(err)
		}
		for cell, exists := range want {
			if _, ok := arts[cell]; ok != exists {
				t.Errorf("%s/%s row exists = %v, want %v", kind, cell, ok, exists)
			}
		}
	}
	for _, k := range []CellKind{KindRoutingTile, KindCoverageTile, KindDEMCell, KindBRouterSegment} {
		if !wrote[k] {
			t.Errorf("wrote[%s] not set", k)
		}
	}
	slices.Sort(f.reloads)
	if !slices.Equal(f.reloads, []ReloadKind{ReloadCoverage, ReloadElevation, ReloadRouting}) {
		t.Fatalf("reloads = %v", f.reloads)
	}
	if len(rep.messages) != 0 {
		t.Fatalf("messages = %v", rep.messages)
	}

	// Nothing flagged: nothing to do.
	did, err = f.cl.Phase(ctx, &cleanupReporter{}, nil)
	if err != nil || did {
		t.Fatalf("second Phase = %v, %v", did, err)
	}
}

func TestCleanupDB_PhaseSkipsACellThatBecameDesired(t *testing.T) {
	f := newCleanupFixture(t)
	ctx := context.Background()
	files := []string{filepath.Join(f.dirs.Routing, "tile_"+clTile+".bin"), filepath.Join(f.dirs.Routing, "tile_"+clTile2+".bin")}
	for _, p := range files {
		writeFile(t, p, "data")
	}
	seedCleanupRows(t, f.tx, Artifact{Kind: KindRoutingTile, Cell: clTile}, Artifact{Kind: KindRoutingTile, Cell: clTile2})
	if _, err := RequestCellCleanup(ctx, txDB{f.tx}, KindRoutingTile, []string{clTile, clTile2}); err != nil {
		t.Fatal(err)
	}
	// After the request an area with routing tiles over 80_170 is written by
	// a writer that does not take requests back (CreateArea does; the phase
	// checks again anyway).
	if _, err := f.tx.Exec(ctx, `
		INSERT INTO geo_areas (id, kind, label, min_lon, min_lat, max_lon, max_lat, features)
		VALUES ('cl-route', 'catalog', 'A', 170.2, 80.2, 170.8, 80.8, '{osm_data,routing_badrouter}')`); err != nil {
		t.Fatal(err)
	}

	rep := &cleanupReporter{}
	did, err := f.cl.Phase(ctx, rep, nil)
	if err != nil || !did {
		t.Fatalf("Phase = %v, %v", did, err)
	}
	mustExist(t, files[0])
	mustBeGone(t, files[1])
	arts, _ := ListArtifacts(ctx, f.tx, KindRoutingTile, []string{clTile, clTile2})
	if a, ok := arts[clTile]; !ok || a.CleanupRequestedAt != nil {
		t.Fatalf("desired cell: row %v, request %v", ok, a.CleanupRequestedAt)
	}
	if _, ok := arts[clTile2]; ok {
		t.Fatal("the undesired cell's row is still there")
	}
	if !slices.Equal(rep.messages, []string{MessageCleanupSkippedDesired}) ||
		rep.params[0]["cells"] != "routing_tile/"+clTile || rep.params[0]["count"] != 1 {
		t.Fatalf("messages = %v %v", rep.messages, rep.params)
	}
}

func TestCleanupDB_PhaseKeepsCellsItCannotDelete(t *testing.T) {
	f := newCleanupFixture(t)
	ctx := context.Background()
	seedCleanupRows(t, f.tx, Artifact{Kind: KindRoutingTile, Cell: clTile}, Artifact{Kind: KindCoverageTile, Cell: clTile})
	// The tile is a directory, not a file; the coverage directory is missing
	// (an unmounted volume must not look like deleted files).
	if err := os.MkdirAll(filepath.Join(f.dirs.Routing, "tile_"+clTile+".bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, k := range []CellKind{KindRoutingTile, KindCoverageTile} {
		if _, err := RequestCellCleanup(ctx, txDB{f.tx}, k, []string{clTile}); err != nil {
			t.Fatal(err)
		}
	}
	rep := &cleanupReporter{}
	did, err := f.cl.Phase(ctx, rep, nil)
	if err != nil || did {
		t.Fatalf("Phase = %v, %v", did, err)
	}
	for _, k := range []CellKind{KindRoutingTile, KindCoverageTile} {
		arts, _ := ListArtifacts(ctx, f.tx, k, []string{clTile})
		if a, ok := arts[clTile]; !ok || a.CleanupRequestedAt == nil {
			t.Errorf("%s: row %v, request %v; want both kept", k, ok, a.CleanupRequestedAt)
		}
	}
	if len(rep.messages) != 1 || rep.messages[0] != MessageCleanupFilesKept || rep.params[0]["count"] != 2 {
		t.Fatalf("messages = %v %v", rep.messages, rep.params)
	}
	// The error of the file system is a detail beside the text.
	if _, ok := rep.params[0]["error"]; ok || rep.params[0]["detail"] == "" || rep.params[0]["detail"] == nil {
		t.Fatalf("params = %v, want the error as detail", rep.params[0])
	}
	if len(f.reloads) != 0 {
		t.Fatalf("reloads = %v", f.reloads)
	}
}

func TestCleanupDB_IntermediateKinds(t *testing.T) {
	f := newCleanupFixture(t)
	ctx := context.Background()
	// "cl-used" is the source of an area; "cl-orphan" of none; "cl-rect" is
	// a rectangle area's extract (it carries the area id).
	if _, err := CreateArea(ctx, f.tx, newTestArea("cl-used", FeatureOSMData), ActionOptions{IgnoreDisk: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.tx.Exec(ctx, `UPDATE geo_areas SET id = 'cl-rect', kind = $1, source_ids = '{}' WHERE id = 'cl-used'`, AreaKindBBox); err != nil {
		t.Fatal(err)
	}
	if _, err := CreateArea(ctx, f.tx, newTestArea("cl-used", FeatureOSMData), ActionOptions{IgnoreDisk: true}); err != nil {
		t.Fatal(err)
	}
	if err := EnsureSource(ctx, f.tx, "cl-orphan", "https://example.invalid/cl-orphan-latest.osm.pbf"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.tx.Exec(ctx, `UPDATE geo_sources SET state = 'present', sequence = 7, size_bytes = 3 WHERE id = 'cl-orphan'`); err != nil {
		t.Fatal(err)
	}
	osmFile := func(n string) string { return filepath.Join(f.dirs.OSM, n) }
	for _, n := range []string{
		"cl-used-latest.osm.pbf", "cl-used-latest-filtered.osm.pbf",
		"cl-orphan-latest.osm.pbf", "cl-orphan-latest-filtered.osm.pbf", "cl-orphan-latest.osm.pbf.part",
		"cl-rect-latest.osm.pbf", "skadia-filter.txt",
	} {
		writeFile(t, osmFile(n), "pbf")
	}
	tif := filepath.Join(f.dirs.DEM, demTempSubdir, "Copernicus_DSM_COG_10_N80_00_E170_00_DEM.tif")
	writeFile(t, tif, "tif")
	hgt := filepath.Join(f.dirs.DEM, "glo30", clDEM+".hgt")
	writeFile(t, hgt, "hgt")

	if _, err := RequestIntermediateCleanup(ctx, f.tx, f.dirs, "../osm", nil); !errors.Is(err, ErrUnknownIntermediate) {
		t.Fatalf("unknown kind: %v", err)
	}
	for _, k := range CleanupKinds {
		if _, err := RequestIntermediateCleanup(ctx, f.tx, f.dirs, k, nil); err != nil {
			t.Fatal(err)
		}
	}
	if got, _ := RequestedIntermediate(ctx, f.tx); !slices.Equal(got, CleanupKinds) {
		t.Fatalf("requested = %v", got)
	}
	// The listing names exactly what the phase deletes.
	areas, err := ListAreas(ctx, f.tx)
	if err != nil {
		t.Fatal(err)
	}
	listed, err := IntermediateFiles(f.dirs, areas, string(IntermediateSource))
	if err != nil || !slices.Equal(listed, []string{osmFile("cl-orphan-latest-filtered.osm.pbf"), osmFile("cl-orphan-latest.osm.pbf"),
		osmFile("cl-orphan-latest.osm.pbf.part")}) {
		t.Fatalf("source files = %v, %v", listed, err)
	}

	did, err := f.cl.Phase(ctx, &cleanupReporter{}, nil)
	if err != nil || !did {
		t.Fatalf("Phase = %v, %v", did, err)
	}
	for _, n := range []string{"cl-orphan-latest.osm.pbf", "cl-orphan-latest-filtered.osm.pbf", "cl-orphan-latest.osm.pbf.part",
		"cl-used-latest-filtered.osm.pbf"} {
		mustBeGone(t, osmFile(n))
	}
	for _, n := range []string{"cl-used-latest.osm.pbf", "cl-rect-latest.osm.pbf", "skadia-filter.txt"} {
		mustExist(t, osmFile(n))
	}
	mustBeGone(t, tif)
	mustExist(t, hgt)
	mustExist(t, f.sentinel)
	s, err := GetSource(ctx, f.tx, "cl-orphan")
	if err != nil || s.State != "known" || s.Sequence != nil {
		t.Fatalf("orphan source row = %+v, %v", s, err)
	}
	if got, _ := RequestedIntermediate(ctx, f.tx); len(got) != 0 {
		t.Fatalf("requests left = %v", got)
	}
}

func TestCleanupDB_IntermediateRequestStaysWhenTheDirectoryIsMissing(t *testing.T) {
	f := newCleanupFixture(t)
	ctx := context.Background()
	writeFile(t, filepath.Join(f.dirs.OSM, "cl-x-latest.osm.pbf"), "pbf")
	if _, err := RequestIntermediateCleanup(ctx, f.tx, f.dirs, string(IntermediateSource), nil); err != nil {
		t.Fatal(err)
	}
	f.cl.Dirs.OSM = filepath.Join(filepath.Dir(f.dirs.OSM), "unmounted")
	rep := &cleanupReporter{}
	if did, err := f.cl.Phase(ctx, rep, nil); err != nil || did {
		t.Fatalf("Phase = %v, %v", did, err)
	}
	if got, _ := RequestedIntermediate(ctx, f.tx); !slices.Equal(got, []string{string(IntermediateSource)}) {
		t.Fatalf("requests = %v", got)
	}
	if !slices.Equal(rep.messages, []string{MessageCleanupIntermediateKept}) {
		t.Fatalf("messages = %v", rep.messages)
	}
	p := rep.params[0]
	if p["kind"] != "source" || p["kind_key"] != "geodata.cleanup.intermediate.source.label" || p["count"] != 0 ||
		p["detail"] == nil {
		t.Fatalf("params = %v", p)
	}
	if _, ok := p["error"]; ok {
		t.Fatalf("params carry the raw error: %v", p)
	}
}

// Files that cannot be deleted are counted in the message (for its plural
// form); the request stays.
func TestCleanupDB_IntermediateKeptCountsFilesLeft(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root deletes files in read-only directories")
	}
	f := newCleanupFixture(t)
	ctx := context.Background()
	tifDir := filepath.Join(f.dirs.DEM, demTempSubdir)
	for _, n := range []string{"a.tif", "b.tif"} {
		writeFile(t, filepath.Join(tifDir, n), "tif")
	}
	if err := os.Chmod(tifDir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(tifDir, 0o755) })
	if _, err := RequestIntermediateCleanup(ctx, f.tx, f.dirs, string(IntermediateDEMSource), nil); err != nil {
		t.Fatal(err)
	}
	rep := &cleanupReporter{}
	if _, err := f.cl.Phase(ctx, rep, nil); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(rep.messages, []string{MessageCleanupIntermediateKept}) || rep.params[0]["count"] != 2 ||
		rep.params[0]["kind_key"] != "geodata.cleanup.intermediate.dem_source.label" {
		t.Fatalf("messages = %v %v", rep.messages, rep.params)
	}
	if got, _ := RequestedIntermediate(ctx, f.tx); !slices.Equal(got, []string{string(IntermediateDEMSource)}) {
		t.Fatalf("requests = %v", got)
	}
}

// A request can be taken back until the run carried it out; the ids are
// checked as for a request, cells without a request are skipped.
func TestCleanupDB_WithdrawCellCleanup(t *testing.T) {
	tx := storeTestTx(t)
	ctx := context.Background()
	seedCleanupRows(t, tx, Artifact{Kind: KindRoutingTile, Cell: clTile}, Artifact{Kind: KindRoutingTile, Cell: clTile2})
	if _, err := RequestCellCleanup(ctx, txDB{tx}, KindRoutingTile, []string{clTile, clTile2}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		kind  CellKind
		cells []string
		want  string
	}{
		{KindRoutingTile, []string{"../80_170"}, "invalid_cell:../80_170"},
		{KindRoutingTile, []string{clDEM}, "wrong_kind:" + clDEM},
		{KindRoutingLandmarks, []string{LandmarksCell}, "wrong_kind:" + LandmarksCell},
	} {
		if _, err := WithdrawCellCleanup(ctx, tx, c.kind, c.cells); cleanupCode(err) != c.want {
			t.Errorf("%v %v: %q, want %q", c.kind, c.cells, cleanupCode(err), c.want)
		}
	}
	n, err := WithdrawCellCleanup(ctx, tx, KindRoutingTile, []string{clTile, clTile, "80_179"})
	if err != nil || n != 1 {
		t.Fatalf("withdraw = %d %v, want 1", n, err)
	}
	arts, _ := ListArtifacts(ctx, tx, KindRoutingTile, nil)
	if arts[clTile].CleanupRequestedAt != nil || arts[clTile2].CleanupRequestedAt == nil {
		t.Fatalf("requests after withdraw: %v %v", arts[clTile].CleanupRequestedAt, arts[clTile2].CleanupRequestedAt)
	}
	if n, err := WithdrawCellCleanup(ctx, tx, KindRoutingTile, []string{clTile}); err != nil || n != 0 {
		t.Fatalf("second withdraw = %d %v", n, err)
	}
}

// A cell an area needs again loses its request; others keep theirs.
func TestCleanupDB_ClearDesiredCleanupRequests(t *testing.T) {
	tx := storeTestTx(t)
	ctx := context.Background()
	seedCleanupRows(t, tx, Artifact{Kind: KindDEMCell, Cell: clDEM}, Artifact{Kind: KindDEMCell, Cell: "N80E175"},
		Artifact{Kind: KindRoutingTile, Cell: clTile})
	for kind, cells := range map[CellKind][]string{KindDEMCell: {clDEM, "N80E175"}, KindRoutingTile: {clTile}} {
		if _, err := RequestCellCleanup(ctx, txDB{tx}, kind, cells); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := ClearDesiredCleanupRequests(ctx, tx); err != nil || n != 0 {
		t.Fatalf("nothing desired: %d %v", n, err)
	}
	// An elevation area over N80E170: the elevation cell is desired, the
	// routing tile of the same place is not (no routing feature).
	if _, err := tx.Exec(ctx, `
		INSERT INTO geo_areas (id, kind, label, min_lon, min_lat, max_lon, max_lat, features)
		VALUES ('cl-desired', 'catalog', 'A', 170.2, 80.2, 170.8, 80.8, '{elevation}')`); err != nil {
		t.Fatal(err)
	}
	if n, err := ClearDesiredCleanupRequests(ctx, tx); err != nil || n != 1 {
		t.Fatalf("clear = %d %v, want 1", n, err)
	}
	dem, _ := ListArtifacts(ctx, tx, KindDEMCell, nil)
	tiles, _ := ListArtifacts(ctx, tx, KindRoutingTile, nil)
	if dem[clDEM].CleanupRequestedAt != nil || dem["N80E175"].CleanupRequestedAt == nil ||
		tiles[clTile].CleanupRequestedAt == nil {
		t.Fatalf("requests: %v %v %v", dem[clDEM].CleanupRequestedAt, dem["N80E175"].CleanupRequestedAt,
			tiles[clTile].CleanupRequestedAt)
	}
}

// A request records the files listed when the admin confirmed them. It is
// refused when the listing no longer matches what the admin saw, or when
// there is nothing to delete. The phase deletes only confirmed files that
// are still listed, keeps files that appeared since, and reports both.
func TestCleanupDB_IntermediateDeletesOnlyTheConfirmedFiles(t *testing.T) {
	f := newCleanupFixture(t)
	ctx := context.Background()
	osmFile := func(n string) string { return filepath.Join(f.dirs.OSM, n) }

	if _, err := RequestIntermediateCleanup(ctx, f.tx, f.dirs, string(IntermediateSource), nil); !isListingCode(err, CleanupNothingToDelete) {
		t.Fatalf("empty kind: %v", err)
	}
	writeFile(t, osmFile("cl-a-latest.osm.pbf"), "aaaa")
	writeFile(t, osmFile("cl-b-latest.osm.pbf"), "bb")
	got, err := RequestIntermediateCleanup(ctx, f.tx, f.dirs, string(IntermediateSource), &IntermediateListing{Count: 1, Bytes: 4})
	if !isListingCode(err, CleanupListingChanged) || got != (IntermediateListing{Count: 2, Bytes: 6}) {
		t.Fatalf("stale confirmation = %+v %v", got, err)
	}
	if reqs, _ := RequestedIntermediate(ctx, f.tx); len(reqs) != 0 {
		t.Fatalf("a refused request was recorded: %v", reqs)
	}
	got, err = RequestIntermediateCleanup(ctx, f.tx, f.dirs, string(IntermediateSource), &IntermediateListing{Count: 2, Bytes: 6})
	if err != nil || got != (IntermediateListing{Count: 2, Bytes: 6}) {
		t.Fatalf("request = %+v %v", got, err)
	}
	entries := SummarizeIntermediate(ListIntermediate(f.dirs, nil))
	if err := AnnotateIntermediateRequests(ctx, f.tx, entries); err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		r := e.CleanupRequest
		if e.Kind == IntermediateSource {
			if r == nil || r.Count != 2 || r.Bytes != 6 || r.RequestedAt.IsZero() {
				t.Fatalf("storage request of source = %+v", r)
			}
		} else if r != nil {
			t.Fatalf("storage request of %s = %+v", e.Kind, r)
		}
	}

	// Before the run one confirmed file goes, a new one appears.
	if err := os.Remove(osmFile("cl-b-latest.osm.pbf")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, osmFile("cl-c-latest.osm.pbf"), "ccc")
	rep := &cleanupReporter{}
	if did, err := f.cl.Phase(ctx, rep, nil); err != nil || !did {
		t.Fatalf("Phase = %v %v", did, err)
	}
	mustBeGone(t, osmFile("cl-a-latest.osm.pbf"))
	mustExist(t, osmFile("cl-c-latest.osm.pbf"))
	if !slices.Equal(rep.messages, []string{MessageCleanupIntermediateChanged}) {
		t.Fatalf("messages = %v", rep.messages)
	}
	p := rep.params[0]
	if p["kind"] != "source" || p["kind_key"] != IntermediateLabelKey("source") || p["count"] != 1 ||
		p["bytes"] != int64(3) || p["gone"] != 1 {
		t.Fatalf("params = %v", p)
	}
	if reqs, _ := RequestedIntermediate(ctx, f.tx); len(reqs) != 0 {
		t.Fatalf("request kept after the run: %v", reqs)
	}
}

// A request can be taken back before the run.
func TestCleanupDB_WithdrawIntermediateCleanup(t *testing.T) {
	f := newCleanupFixture(t)
	ctx := context.Background()
	writeFile(t, filepath.Join(f.dirs.OSM, "cl-a-latest.osm.pbf"), "aaaa")
	if _, err := RequestIntermediateCleanup(ctx, f.tx, f.dirs, string(IntermediateSource), nil); err != nil {
		t.Fatal(err)
	}
	if _, err := WithdrawIntermediateCleanup(ctx, f.tx, "part"); !errors.Is(err, ErrUnknownIntermediate) {
		t.Fatalf("withdraw of a kind that cannot be deleted: %v", err)
	}
	if ok, err := WithdrawIntermediateCleanup(ctx, f.tx, string(IntermediateSource)); err != nil || !ok {
		t.Fatalf("withdraw = %v %v", ok, err)
	}
	if ok, err := WithdrawIntermediateCleanup(ctx, f.tx, string(IntermediateSource)); err != nil || ok {
		t.Fatalf("second withdraw = %v %v", ok, err)
	}
	if did, err := f.cl.Phase(ctx, &cleanupReporter{}, nil); err != nil || did {
		t.Fatalf("Phase = %v %v", did, err)
	}
	mustExist(t, filepath.Join(f.dirs.OSM, "cl-a-latest.osm.pbf"))
}

// A request stored in the older format (only a time) confirmed no file:
// the run deletes nothing, reports the files it kept and drops the request.
func TestCleanupDB_IntermediateRequestOfOlderFormat(t *testing.T) {
	f := newCleanupFixture(t)
	ctx := context.Background()
	writeFile(t, filepath.Join(f.dirs.OSM, "cl-a-latest.osm.pbf"), "aaaa")
	if _, err := f.tx.Exec(ctx, `INSERT INTO server_settings (key, value, encrypted, updated_at)
		VALUES ('geodata.cleanup_intermediate.source', '2026-12-01T00:00:00Z', false, now())`); err != nil {
		t.Fatal(err)
	}
	rep := &cleanupReporter{}
	if _, err := f.cl.Phase(ctx, rep, nil); err != nil {
		t.Fatal(err)
	}
	mustExist(t, filepath.Join(f.dirs.OSM, "cl-a-latest.osm.pbf"))
	if !slices.Equal(rep.messages, []string{MessageCleanupIntermediateChanged}) || rep.params[0]["count"] != 1 {
		t.Fatalf("messages = %v %v", rep.messages, rep.params)
	}
	if reqs, _ := RequestedIntermediate(ctx, f.tx); len(reqs) != 0 {
		t.Fatalf("requests = %v", reqs)
	}
}

func isListingCode(err error, code string) bool {
	var le *IntermediateListingError
	return errors.As(err, &le) && le.Code == code
}

// Writing a cell takes its cleanup request back: a step writes only cells
// an area needs.
func TestCleanupDB_UpsertClearsTheRequest(t *testing.T) {
	tx := storeTestTx(t)
	ctx := context.Background()
	seedCleanupRows(t, tx, Artifact{Kind: KindRoutingTile, Cell: clTile}, Artifact{Kind: KindRoutingTile, Cell: clTile2})
	if _, err := RequestCellCleanup(ctx, txDB{tx}, KindRoutingTile, []string{clTile, clTile2}); err != nil {
		t.Fatal(err)
	}
	size, origin := int64(5), OriginBuild
	if err := UpsertArtifacts(ctx, tx, []Artifact{{Kind: KindRoutingTile, Cell: clTile, State: ArtifactPresent,
		Origin: &origin, SizeBytes: &size}}); err != nil {
		t.Fatal(err)
	}
	arts, _ := ListArtifacts(ctx, tx, KindRoutingTile, nil)
	if arts[clTile].CleanupRequestedAt != nil || arts[clTile2].CleanupRequestedAt == nil {
		t.Fatalf("requests after the write: %v %v", arts[clTile].CleanupRequestedAt, arts[clTile2].CleanupRequestedAt)
	}
}

// Adding an area, or a feature to one, takes back the requests of the
// cells it needs. A cell needed in between is not deleted on the old
// request once it falls out of use again.
func TestCleanupDB_AreaChangesClearRequestsOfDesiredCells(t *testing.T) {
	f := newCleanupFixture(t)
	ctx := context.Background()
	writeFile(t, filepath.Join(f.dirs.DEM, "glo30", clDEM+".hgt"), "hgt")
	seedCleanupRows(t, f.tx, Artifact{Kind: KindDEMCell, Cell: clDEM}, Artifact{Kind: KindRoutingTile, Cell: clTile})
	request := func() {
		t.Helper()
		for kind, cell := range map[CellKind]string{KindDEMCell: clDEM, KindRoutingTile: clTile} {
			if _, err := RequestCellCleanup(ctx, txDB{f.tx}, kind, []string{cell}); err != nil {
				t.Fatal(err)
			}
		}
	}
	requested := func(kind CellKind, cell string) bool {
		t.Helper()
		arts, err := ListArtifacts(ctx, f.tx, kind, []string{cell})
		if err != nil {
			t.Fatal(err)
		}
		return arts[cell].CleanupRequestedAt != nil
	}
	request()

	// A new area with elevation over the cell.
	bbox := BBox{MinLon: 170.2, MinLat: 80.2, MaxLon: 170.8, MaxLat: 80.8}
	if _, err := CreateArea(ctx, txDB{f.tx}, cleanupArea("cl-new", bbox, FeatureElevation), ActionOptions{IgnoreDisk: true}); err != nil {
		t.Fatal(err)
	}
	if requested(KindDEMCell, clDEM) || !requested(KindRoutingTile, clTile) {
		t.Fatalf("after CreateArea: dem %v tile %v", requested(KindDEMCell, clDEM), requested(KindRoutingTile, clTile))
	}
	if _, err := RequestDelete(ctx, txDB{f.tx}, "cl-new", ActionOptions{}); err != nil {
		t.Fatal(err)
	}

	// An area without elevation gains it by a patch, then loses it again.
	request()
	if _, err := CreateArea(ctx, txDB{f.tx}, cleanupArea("cl-patch", bbox, FeatureOSMData), ActionOptions{IgnoreDisk: true}); err != nil {
		t.Fatal(err)
	}
	if !requested(KindDEMCell, clDEM) {
		t.Fatal("an area without elevation took the request back")
	}
	if _, err := PatchArea(ctx, txDB{f.tx}, "cl-patch", AreaPatch{Features: []Feature{FeatureOSMData, FeatureElevation}},
		ActionOptions{IgnoreDisk: true}); err != nil {
		t.Fatal(err)
	}
	if requested(KindDEMCell, clDEM) {
		t.Fatal("request kept after the patch made the cell desired")
	}
	if _, err := PatchArea(ctx, txDB{f.tx}, "cl-patch", AreaPatch{Features: []Feature{FeatureOSMData}},
		ActionOptions{IgnoreDisk: true}); err != nil {
		t.Fatal(err)
	}
	if did, err := f.cl.Phase(ctx, &cleanupReporter{}, nil); err != nil {
		t.Fatalf("Phase = %v %v", did, err)
	}
	mustExist(t, filepath.Join(f.dirs.DEM, "glo30", clDEM+".hgt"))
}
