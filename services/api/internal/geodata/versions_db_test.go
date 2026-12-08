package geodata

import (
	"context"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestVersionsDB_RoutingTileInputs(t *testing.T) {
	tx := storeTestTx(t)
	ctx := context.Background()
	env := VersionEnv{Dirs: Dirs{DEM: filepath.Join(t.TempDir(), "dem")}}
	areas := []Area{testVersionArea("vt", 1, BBox{MinLon: 80.2, MinLat: 70.2, MaxLon: 80.8, MaxLat: 70.8},
		FeatureElevation, FeatureCoverage, FeatureRoutingBadRouter)}
	version := func() string {
		t.Helper()
		got, err := InputVersions(ctx, tx, env, KindRoutingTile, []string{"70_80"}, areas)
		if err != nil || len(got["70_80"]) != 64 {
			t.Fatalf("InputVersions = %v, %v", got, err)
		}
		return got["70_80"]
	}
	v0 := version()
	changed := func(name string, want bool) {
		t.Helper()
		v := version()
		if (v != v0) != want {
			t.Fatalf("%s: version changed = %v, want %v", name, v != v0, want)
		}
		v0 = v
	}

	origin := OriginBuild
	built := time.Date(2026, 12, 1, 3, 0, 0, 0, time.UTC)
	if err := UpsertArtifacts(ctx, tx, []Artifact{{Kind: KindCoverageTile, Cell: "70_80", State: ArtifactPresent,
		Origin: &origin, BuiltAt: &built}}); err != nil {
		t.Fatal(err)
	}
	changed("coverage built", true)
	if err := UpsertArtifacts(ctx, tx, []Artifact{{Kind: KindCoverageTile, Cell: "70_81", State: ArtifactPresent,
		Origin: &origin, BuiltAt: &built}}); err != nil {
		t.Fatal(err)
	}
	changed("neighbour coverage built", false)
	rebuilt := built.Add(time.Hour)
	if err := UpsertArtifacts(ctx, tx, []Artifact{{Kind: KindCoverageTile, Cell: "70_80", State: ArtifactPresent,
		Origin: &origin, BuiltAt: &rebuilt}}); err != nil {
		t.Fatal(err)
	}
	changed("coverage rebuilt", true)

	writeVersionFile(t, filepath.Join(env.Dirs.DEM, "glo30", "N70E080.hgt"), "glo")
	changed("own elevation cell", true)
	writeVersionFile(t, filepath.Join(env.Dirs.DEM, "glo30", "N69E079.hgt"), "glo")
	changed("diagonal neighbour elevation cell (tile border)", true)
	writeVersionFile(t, filepath.Join(env.Dirs.DEM, "glo30", "N72E080.hgt"), "glo")
	changed("elevation cell beyond the neighbours", false)
	writeVersionFile(t, filepath.Join(env.Dirs.DEM, "sonny-1", "N70E080.hgt"), "finer")
	changed("higher-resolution directory takes over", true)
	writeVersionFile(t, filepath.Join(env.Dirs.DEM, "glo30", "N70E080.hgt"), "glo, downloaded again")
	changed("shadowed lower-resolution file", false)

	areas = append(areas, testVersionArea("vt-nb", 1, BBox{MinLon: 81.2, MinLat: 71.2, MaxLon: 81.8, MaxLat: 71.8}))
	changed("neighbour area imported", true)
}

func TestVersionsDB_CellsToBuild(t *testing.T) {
	tx := storeTestTx(t)
	ctx := context.Background()
	env := VersionEnv{}
	cov := func(gen, derived int64) Area {
		a := testVersionArea("vc", gen, BBox{MinLon: 80.2, MinLat: 70.2, MaxLon: 82.8, MaxLat: 70.8}, FeatureCoverage)
		a.DerivedGeneration[FeatureCoverage] = derived
		return a
	}
	areas := []Area{cov(2, 2)}
	cells := []string{"70_80", "70_81", "70_82", "70_83"}

	origin := OriginBuild
	if err := UpsertArtifacts(ctx, tx, []Artifact{
		{Kind: KindCoverageTile, Cell: "70_80", State: ArtifactPresent, Origin: &origin},
		{Kind: KindCoverageTile, Cell: "70_81", State: ArtifactEmpty, Origin: &origin},
		{Kind: KindCoverageTile, Cell: "70_82", State: ArtifactFailed, Origin: &origin, Error: &ErrorInfo{Code: "x"}},
	}); err != nil {
		t.Fatal(err)
	}
	status := func() CellStatus {
		t.Helper()
		st, err := CellsToBuild(ctx, tx, env, KindCoverageTile, cells, areas)
		if err != nil {
			t.Fatal(err)
		}
		return st
	}

	// Rows without version: current while the area built from its import.
	st := status()
	if !slices.Equal(st.Missing, []string{"70_83"}) || !slices.Equal(st.Failed, []string{"70_82"}) || len(st.Outdated) != 0 {
		t.Fatalf("status = %+v", st)
	}
	if !slices.Equal(st.All(), []string{"70_82", "70_83"}) {
		t.Fatalf("All = %v", st.All())
	}
	areas = []Area{cov(3, 2)}
	if st := status(); !slices.Equal(st.Outdated, []string{"70_80", "70_81"}) {
		t.Fatalf("after a new import: %+v", st)
	}

	// Versioned rows: equal is current, different outdated.
	current, err := InputVersions(ctx, tx, env, KindCoverageTile, []string{"70_80", "70_81"}, areas)
	if err != nil {
		t.Fatal(err)
	}
	if err := SetInputVersions(ctx, tx, KindCoverageTile, current); err != nil {
		t.Fatal(err)
	}
	if st := status(); len(st.Outdated) != 0 {
		t.Fatalf("after storing the versions: %+v", st)
	}
	areas = []Area{cov(4, 4)}
	if st := status(); !slices.Equal(st.Outdated, []string{"70_80", "70_81"}) {
		t.Fatalf("versioned rows after a new import: %+v", st)
	}

	// Segments in download mode are never outdated; in build mode a row
	// without version is.
	dl := OriginDownload
	if err := UpsertArtifacts(ctx, tx, []Artifact{
		{Kind: KindBRouterSegment, Cell: "E80_N70", State: ArtifactPresent, Origin: &dl},
		{Kind: KindBRouterSegment, Cell: "E85_N70", State: ArtifactPresent, Origin: &dl, InputVersion: new(`"etag-1"`)},
	}); err != nil {
		t.Fatal(err)
	}
	segs := []string{"E80_N70", "E85_N70"}
	st, err = CellsToBuild(ctx, tx, VersionEnv{Mode: BRouterModeDownload}, KindBRouterSegment, segs, areas)
	if err != nil || len(st.Outdated) != 0 || len(st.Missing) != 0 {
		t.Fatalf("download mode = %+v, %v", st, err)
	}
	st, err = CellsToBuild(ctx, tx, VersionEnv{Mode: BRouterModeBuild, Dirs: Dirs{DEM: t.TempDir()}}, KindBRouterSegment, segs, areas)
	if err != nil || !slices.Equal(st.Outdated, segs) {
		t.Fatalf("build mode = %+v, %v", st, err)
	}

	// Elevation cells without version stay current.
	if err := UpsertArtifacts(ctx, tx, []Artifact{{Kind: KindDEMCell, Cell: "N70E080", State: ArtifactPresent, Origin: &dl}}); err != nil {
		t.Fatal(err)
	}
	if st, err := CellsToBuild(ctx, tx, env, KindDEMCell, []string{"N70E080"}, areas); err != nil || len(st.All()) != 0 {
		t.Fatalf("dem = %+v, %v", st, err)
	}
	if _, err := CellsToBuild(ctx, tx, env, KindDEMCell, []string{"N70E080", "*"}, areas); err == nil {
		t.Fatal("invalid cell accepted")
	}
}

func TestVersionsDB_Landmarks(t *testing.T) {
	tx := storeTestTx(t)
	ctx := context.Background()
	env := VersionEnv{}
	if _, err := tx.Exec(ctx, `DELETE FROM geo_artifacts WHERE kind IN ('routing_tile', 'routing_landmarks')`); err != nil {
		t.Fatal(err)
	}
	origin := OriginBuild
	if err := UpsertArtifacts(ctx, tx, []Artifact{
		{Kind: KindRoutingLandmarks, Cell: LandmarksCell, State: ArtifactPresent, Origin: &origin},
		{Kind: KindRoutingTile, Cell: "70_80", State: ArtifactPresent, Origin: &origin},
		{Kind: KindRoutingTile, Cell: "70_81", State: ArtifactEmpty, Origin: &origin},
	}); err != nil {
		t.Fatal(err)
	}
	lm := []string{LandmarksCell}
	outdated := func() bool {
		t.Helper()
		st, err := CellsToBuild(ctx, tx, env, KindRoutingLandmarks, lm, nil)
		if err != nil {
			t.Fatal(err)
		}
		return len(st.Outdated) == 1
	}
	version := func() string {
		t.Helper()
		got, err := InputVersions(ctx, tx, env, KindRoutingLandmarks, lm, nil)
		if err != nil || len(got[LandmarksCell]) != 64 {
			t.Fatalf("landmark version = %v, %v", got, err)
		}
		return got[LandmarksCell]
	}

	if outdated() {
		t.Fatal("landmarks without version outdated although no tile has a version")
	}
	v0 := version()
	if err := SetInputVersions(ctx, tx, KindRoutingTile, map[string]string{"70_81": "empty-v"}); err != nil {
		t.Fatal(err)
	}
	if outdated() || version() != v0 {
		t.Fatal("an empty tile changed the landmarks")
	}
	if err := SetInputVersions(ctx, tx, KindRoutingTile, map[string]string{"70_80": "tile-v1"}); err != nil {
		t.Fatal(err)
	}
	if !outdated() {
		t.Fatal("landmarks without version current after a tile was built")
	}
	v1 := version()
	if v1 == v0 {
		t.Fatal("tile version not part of the landmark version")
	}
	if err := SetInputVersions(ctx, tx, KindRoutingLandmarks, map[string]string{LandmarksCell: v1}); err != nil {
		t.Fatal(err)
	}
	if outdated() {
		t.Fatal("landmarks with the current version outdated")
	}
	if err := UpsertArtifacts(ctx, tx, []Artifact{{Kind: KindRoutingTile, Cell: "71_80", State: ArtifactPresent, Origin: &origin}}); err != nil {
		t.Fatal(err)
	}
	if !outdated() {
		t.Fatal("a new tile did not make the landmarks outdated")
	}
}
