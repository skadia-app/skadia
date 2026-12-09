package geodata

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

// The reconcile run as the server wires it: NewReconcileConfig over the
// work preview, the inventory pass at the run start, the landmark data and
// the cleanup after the areas. The steps of the map data are the harness's
// fakes; coverage and routing tiles are the real steps over fake builders.
//
// Two areas share their cells. A new import of one makes the shared cells
// outdated: they are built once again, and the landmark data once after
// them. In the same run the cleanup deletes the files and the row of a cell
// no area needs, and the requested intermediate kinds exactly as the storage
// view listed them.
func TestReconcile_WiredRunRebuildsOutdatedCellsAndCleansUp(t *testing.T) {
	e := newStepEnv(t)
	h := e.h
	ctx := context.Background()
	const areaA, areaB = "int-a", "int-b"
	for _, id := range []string{areaA, areaB} {
		h.addArea(id, FeatureOSMData, FeatureElevation, FeatureCoverage, FeatureRoutingBadRouter)
	}
	if err := MarkAdopted(ctx, h.tx, "test"); err != nil {
		t.Fatal(err)
	}
	// The elevation cell of the bbox is on disk (the harness's elevation
	// step only writes rows; the inventory keeps rows of files it finds).
	writeFile(t, filepath.Join(e.dirs.DEM, "glo30", "N46E010.hgt"), "hgt")

	shared := "46_10" // recBBox holds one 1° cell
	e.covCells = []Cell{{Kind: KindCoverageTile, Lat: 46, Lon: 10}}
	e.tiles.cells = []Cell{{Kind: KindRoutingTile, Lat: 46, Lon: 10}}
	e.useRealSteps(StepCoverageBuild, StepRoutingTiles)

	// The wiring of the server (cmd/api), with the harness's hooks for the
	// disk, the window, run requests and version bumps.
	policy := func() Policy { return Policy{DerivedRebuild: DerivedRebuildManual, BRouterMode: BRouterModeDownload} }
	env := PlanEnv{DB: h.tx, Volumes: Volumes{Dirs: e.dirs}, Versions: e.steps.VersionEnv(), Policy: policy}
	cfg := NewReconcileConfig(h.tx, h.steps(), env, nil)
	cfg.InventoryPass = NewInventoryPass(h.tx, e.dirs)
	lm := &fakeLandmarks{}
	cleanup := &Cleanup{DB: h.tx, Dirs: e.dirs}
	cfg.Phases = []RunPhase{e.steps.LandmarksPhase(lm), cleanup.Phase}
	cfg.CheckDisk = func(context.Context, tasks.DiskNeed) tasks.DiskCheck { return tasks.DiskCheck{OK: true} }
	cfg.WindowOpen = func() bool { return true }
	cfg.RequestRun = func(context.Context, tasks.RequestMode) error { return nil }
	cfg.VersionChanged = func(_ context.Context, v int64) { h.versions = append(h.versions, v) }
	run := func(label string) {
		t.Helper()
		h.calls = nil
		if err := NewReconciler(cfg).Run(ctx, tasks.RunContext{JobID: h.jobID, Reporter: h.rep}); err != nil {
			t.Fatalf("%s: %v", label, err)
		}
	}

	// First run: both areas import. The second import changes the inputs of
	// the shared cells the first area built, so they are built again for
	// it; the landmark data is computed once, after both areas.
	run("first run")
	if len(e.covOpts) != 2 || len(e.tiles.opts) != 2 || len(lm.opts) != 1 {
		t.Fatalf("first run builds: coverage %d tiles %d landmarks %d", len(e.covOpts), len(e.tiles.opts), len(lm.opts))
	}
	for _, id := range []string{areaA, areaB} {
		if a := h.area(id); a.Pending() || a.OSMGeneration != 1 || a.DerivedGeneration[FeatureCoverage] != 1 {
			t.Fatalf("%s after the first run: %+v", id, a)
		}
	}
	firstVersion := cellVersion(t, h.tx, KindCoverageTile, shared)

	// A new import of area A; area B has a change without new map data.
	if _, err := RequestReimport(ctx, h.tx, areaA, ActionOptions{}); err != nil {
		t.Fatal(err)
	}
	h.exec(`UPDATE geo_areas SET desired_rev = desired_rev + 1, manual_requested_at = now() - interval '1 hour' WHERE id = $1`, areaB)

	// A coverage cell no area needs, with its files and its row, flagged
	// for deletion.
	unassigned := Cell{Kind: KindCoverageTile, Lat: 40, Lon: 0}
	name, _ := unassigned.FileName()
	var unassignedFiles []string
	for _, l := range CoverageLayers {
		p := filepath.Join(e.dirs.Coverage, l, name)
		writeFile(t, p, "cov")
		unassignedFiles = append(unassignedFiles, p)
	}
	size := int64(3)
	origin := OriginBuild
	if err := UpsertArtifacts(ctx, h.tx, []Artifact{{Kind: KindCoverageTile, Cell: unassigned.ID(), State: ArtifactPresent,
		Origin: &origin, SizeBytes: &size}}); err != nil {
		t.Fatal(err)
	}
	if n, err := RequestCellCleanup(ctx, h.tx, KindCoverageTile, []string{unassigned.ID()}); err != nil || n != 1 {
		t.Fatalf("cleanup request = %d, %v", n, err)
	}

	// Intermediate files: an unused source with its filtered copy, the
	// filtered copy of a source in use, and files that are not requested.
	osmFile := func(n string) string { return filepath.Join(e.dirs.OSM, n) }
	for _, n := range []string{
		"int-orphan-latest.osm.pbf", "int-orphan-latest-filtered.osm.pbf",
		areaA + "-latest.osm.pbf", areaA + "-latest-filtered.osm.pbf", areaB + "-latest.osm.pbf.part",
	} {
		writeFile(t, osmFile(n), "pbf")
	}
	tif := filepath.Join(e.dirs.DEM, demTempSubdir, "Copernicus_DSM_COG_10_N46_00_E010_00_DEM.tif")
	writeFile(t, tif, "tif")
	areas, err := ListAreas(ctx, h.tx)
	if err != nil {
		t.Fatal(err)
	}
	var listed []string
	for _, k := range []IntermediateKind{IntermediateSource, IntermediateFiltered} {
		files, err := IntermediateFiles(e.dirs, areas, string(k))
		if err != nil {
			t.Fatal(err)
		}
		listed = append(listed, files...)
		if _, err := RequestIntermediateCleanup(ctx, h.tx, e.dirs, string(k), nil); err != nil {
			t.Fatal(err)
		}
	}
	slices.Sort(listed)
	want := []string{osmFile(areaA + "-latest-filtered.osm.pbf"), osmFile("int-orphan-latest-filtered.osm.pbf"),
		osmFile("int-orphan-latest.osm.pbf")}
	if !slices.Equal(listed, want) {
		t.Fatalf("listed = %v, want %v", listed, want)
	}

	// Second run.
	run("second run")

	// The outdated shared cells were built once (by area A; area B found
	// them current), the landmark data once after them.
	if len(e.covOpts) != 3 || len(e.tiles.opts) != 3 || len(lm.opts) != 2 {
		t.Fatalf("second run builds: coverage %d tiles %d landmarks %d", len(e.covOpts), len(e.tiles.opts), len(lm.opts))
	}
	if got := e.covOpts[2].Cells; len(got) != 1 {
		t.Fatalf("coverage cells built = %v", got)
	}
	a := h.area(areaA)
	if a.Pending() || a.OSMGeneration != 2 || a.DerivedGeneration[FeatureCoverage] != 2 || a.DerivedGeneration[FeatureRoutingBadRouter] != 2 {
		t.Fatalf("area A after the second run: %+v", a)
	}
	if b := h.area(areaB); b.Pending() {
		t.Fatalf("area B still pending: %+v", b)
	}
	areas, err = ListAreas(ctx, h.tx)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []CellKind{KindCoverageTile, KindRoutingTile} {
		st, err := CellsToBuild(ctx, h.tx, e.steps.VersionEnv(), k, []string{shared}, areas)
		if err != nil || len(st.All()) != 0 {
			t.Fatalf("%s %s after the second run: %+v, %v", k, shared, st, err)
		}
	}
	if v := cellVersion(t, h.tx, KindCoverageTile, shared); v == firstVersion {
		t.Fatal("the shared coverage cell kept the version of the first import")
	}
	if row, ok := landmarksRow(t, h.tx); !ok || row.State != ArtifactPresent {
		t.Fatalf("landmarks row %+v", row)
	}

	// The unassigned cell is gone with every layer file and its row.
	for _, p := range unassignedFiles {
		mustBeGone(t, p)
	}
	rows, err := ListArtifacts(ctx, h.tx, KindCoverageTile, []string{unassigned.ID(), shared})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := rows[unassigned.ID()]; ok {
		t.Fatalf("row of the deleted cell left: %+v", rows[unassigned.ID()])
	}
	if r := rows[shared]; r.State != ArtifactPresent {
		t.Fatalf("shared cell row %+v", r)
	}

	// Exactly the listed intermediate files are gone.
	for _, p := range listed {
		mustBeGone(t, p)
	}
	for _, p := range []string{osmFile(areaA + "-latest.osm.pbf"), osmFile(areaB + "-latest.osm.pbf.part"), tif} {
		mustExist(t, p)
	}
	if got, _ := RequestedIntermediate(ctx, h.tx); len(got) != 0 {
		t.Fatalf("intermediate requests left: %v", got)
	}
	if _, err := os.Stat(filepath.Join(e.dirs.Coverage, CoverageLayers[0], "46_10.bin")); err != nil {
		t.Fatalf("shared coverage file: %v", err)
	}
}

// cellVersion returns the stored input version of a cell ("" without one).
func cellVersion(t *testing.T, q Querier, kind CellKind, cell string) string {
	t.Helper()
	rows, err := ListArtifacts(context.Background(), q, kind, []string{cell})
	if err != nil {
		t.Fatal(err)
	}
	if r, ok := rows[cell]; ok && r.InputVersion != nil {
		return *r.InputVersion
	}
	return ""
}
