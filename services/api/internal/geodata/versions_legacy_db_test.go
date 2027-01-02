package geodata

import (
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/routing/graph"
)

// writeTileHeader writes a routing tile file whose header carries format
// version v and the given content version, with the given mtime (the header
// cache keys on size and mtime).
func writeTileHeader(t *testing.T, path string, v uint32, content uint16, mtime time.Time) {
	t.Helper()
	b := make([]byte, graph.HeaderSize)
	copy(b, graph.Magic)
	binary.LittleEndian.PutUint32(b[4:8], v)
	binary.LittleEndian.PutUint16(b[62:64], content)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatal(err)
	}
}

// setBuildVersion sets BuildVersion of kind for the test.
func setBuildVersion(t *testing.T, kind CellKind, v int) {
	t.Helper()
	old := BuildVersion[kind]
	BuildVersion[kind] = v
	t.Cleanup(func() { BuildVersion[kind] = old })
}

// A routing tile without a stored version is outdated when the header of
// its file names another format version: an adopted tile in an older format
// is rebuilt after an upgrade, even while the areas' generations are
// current.
func TestVersionsDB_LegacyTileInAnOlderFormatIsOutdated(t *testing.T) {
	tx := storeTestTx(t)
	ctx := context.Background()
	dir := t.TempDir()
	env := VersionEnv{Dirs: Dirs{Routing: dir}}
	a := testVersionArea("vl", 2, BBox{MinLon: 80.2, MinLat: 70.2, MaxLon: 80.8, MaxLat: 70.8}, FeatureRoutingBadRouter)
	a.DerivedGeneration[FeatureRoutingBadRouter] = 2
	areas := []Area{a}
	origin := OriginBuild
	if err := UpsertArtifacts(ctx, tx, []Artifact{{Kind: KindRoutingTile, Cell: "70_80", State: ArtifactPresent, Origin: &origin}}); err != nil {
		t.Fatal(err)
	}
	outdated := func() bool {
		t.Helper()
		st, err := CellsToBuild(ctx, tx, env, KindRoutingTile, []string{"70_80"}, areas)
		if err != nil {
			t.Fatal(err)
		}
		return slices.Equal(st.Outdated, []string{"70_80"})
	}

	if outdated() {
		t.Fatal("a tile whose file is missing is outdated (the inventory decides about it)")
	}
	path := filepath.Join(dir, "tile_70_80.bin")
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	writeTileHeader(t, path, graph.FormatVersion, graph.ContentVersion, t0)
	if outdated() {
		t.Fatal("a tile in the current format is outdated")
	}
	writeTileHeader(t, path, graph.FormatVersion-1, graph.ContentVersion, t0.Add(time.Minute))
	if !outdated() {
		t.Fatal("a tile in an older format is current")
	}
	if err := os.WriteFile(path, []byte("not a tile"), 0o644); err != nil {
		t.Fatal(err)
	}
	if outdated() {
		t.Fatal("a file without a tile header is outdated")
	}

	// A stored version decides alone: the header is not read.
	writeTileHeader(t, path, graph.FormatVersion-1, graph.ContentVersion, t0.Add(2*time.Minute))
	cur, err := InputVersions(ctx, tx, env, KindRoutingTile, []string{"70_80"}, areas)
	if err != nil {
		t.Fatal(err)
	}
	if err := SetInputVersions(ctx, tx, KindRoutingTile, cur); err != nil {
		t.Fatal(err)
	}
	if outdated() {
		t.Fatal("a versioned tile with the current version is outdated")
	}
}

// A BuildVersion above 1 makes every cell without a stored version of the
// kind outdated: such a cell predates the bump.
func TestVersionsDB_BuildVersionBumpReachesLegacyCells(t *testing.T) {
	tx := storeTestTx(t)
	ctx := context.Background()
	env := VersionEnv{}
	if _, err := tx.Exec(ctx, `DELETE FROM geo_artifacts WHERE kind IN ('routing_tile', 'routing_landmarks')`); err != nil {
		t.Fatal(err)
	}
	a := testVersionArea("vb", 2, BBox{MinLon: 80.2, MinLat: 70.2, MaxLon: 80.8, MaxLat: 70.8}, FeatureCoverage)
	a.DerivedGeneration[FeatureCoverage] = 2
	areas := []Area{a}
	origin := OriginBuild
	if err := UpsertArtifacts(ctx, tx, []Artifact{
		{Kind: KindCoverageTile, Cell: "70_80", State: ArtifactPresent, Origin: &origin},
		{Kind: KindRoutingLandmarks, Cell: LandmarksCell, State: ArtifactPresent, Origin: &origin},
		{Kind: KindRoutingTile, Cell: "70_80", State: ArtifactPresent, Origin: &origin},
		{Kind: KindDEMCell, Cell: "N70E080", State: ArtifactPresent, Origin: &origin},
	}); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		kind CellKind
		cell string
	}{
		{KindCoverageTile, "70_80"},
		{KindRoutingLandmarks, LandmarksCell},
		{KindDEMCell, "N70E080"},
	}
	for _, c := range cases {
		st, err := CellsToBuild(ctx, tx, env, c.kind, []string{c.cell}, areas)
		if err != nil || len(st.Outdated) != 0 {
			t.Fatalf("%s at build version 1: %+v, %v", c.kind, st, err)
		}
	}
	for _, c := range cases {
		setBuildVersion(t, c.kind, 2)
		st, err := CellsToBuild(ctx, tx, env, c.kind, []string{c.cell}, areas)
		if err != nil || !slices.Equal(st.Outdated, []string{c.cell}) {
			t.Fatalf("%s after a build version bump: %+v, %v", c.kind, st, err)
		}
	}
}

// Tiles built before the content version existed are told apart by their
// file, but nothing builds them by itself: no run, no update and no monthly
// rebuild. Once their inputs change they are outdated like any other tile.
func TestVersionsDB_OlderTileContentNeedsNoWork(t *testing.T) {
	pool, _ := strict.Open(t)
	ctx := dbaccount.System(t.Context(), dbaccount.Maps)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	env := VersionEnv{Dirs: Dirs{Routing: t.TempDir()}}
	a := testVersionArea("vc", 2, BBox{MinLon: 80.2, MinLat: 70.2, MaxLon: 84.8, MaxLat: 70.8}, FeatureRoutingBadRouter)
	a.DerivedGeneration[FeatureRoutingBadRouter] = 2
	areas := []Area{a}
	const older, olderUnversioned, current, unreadable, missing = "70_80", "70_81", "70_82", "70_83", "70_84"
	cells := []string{older, olderUnversioned, current, unreadable, missing}
	origin := OriginBuild
	var rows []Artifact
	for _, c := range cells {
		rows = append(rows, Artifact{Kind: KindRoutingTile, Cell: c, State: ArtifactPresent, Origin: &origin})
	}
	if err := UpsertArtifacts(ctx, tx, rows); err != nil {
		t.Fatal(err)
	}
	stored, err := InputVersions(ctx, tx, env, KindRoutingTile, []string{older, current, unreadable, missing}, areas)
	if err != nil {
		t.Fatal(err)
	}
	if err := SetInputVersions(ctx, tx, KindRoutingTile, stored); err != nil {
		t.Fatal(err)
	}
	file := func(cell string) string { return filepath.Join(env.Dirs.Routing, "tile_"+cell+".bin") }
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	writeTileHeader(t, file(older), graph.FormatVersion, graph.ContentVersion-1, t0)
	writeTileHeader(t, file(olderUnversioned), graph.FormatVersion, graph.ContentVersion-1, t0)
	writeTileHeader(t, file(current), graph.FormatVersion, graph.ContentVersion, t0)
	if err := os.WriteFile(file(unreadable), []byte("not a tile"), 0o644); err != nil {
		t.Fatal(err)
	}

	status, err := AreaCellStatus(ctx, tx, env, a, areas)
	if err != nil {
		t.Fatal(err)
	}
	st := status[KindRoutingTile]
	if want := []string{older, olderUnversioned}; !slices.Equal(st.OlderContent, want) || len(st.All()) != 0 {
		t.Fatalf("status = %+v, want older content %v and no work", st, want)
	}
	var work WorkState
	work.SetCells(status)
	if work.cellsDue(KindRoutingTile) {
		t.Error("older content counts as due")
	}

	// A program of the version before replaces a file without changing its inputs.
	writeTileHeader(t, file(current), graph.FormatVersion, 0, t0.Add(time.Minute))
	st, err = CellsToBuild(ctx, tx, env, KindRoutingTile, []string{current}, areas)
	if err != nil || len(st.All()) != 0 || !slices.Equal(st.OlderContent, []string{current}) {
		t.Errorf("status after an older build = %+v, %v, want older content", st, err)
	}

	areas[0].OSMGeneration, areas[0].DerivedGeneration[FeatureRoutingBadRouter] = 3, 3
	st, err = CellsToBuild(ctx, tx, env, KindRoutingTile, []string{older, olderUnversioned}, areas)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{older}; !slices.Equal(st.Outdated, want) || !slices.Equal(st.OlderContent, []string{olderUnversioned}) {
		t.Errorf("status after an import = %+v, want %v outdated", st, want)
	}
}
