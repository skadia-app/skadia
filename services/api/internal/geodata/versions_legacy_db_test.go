package geodata

import (
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/routing/graph"
)

// writeTileHeader writes a routing tile file whose header carries format
// version v, with the given mtime (the format cache keys on size and mtime).
func writeTileHeader(t *testing.T, path string, v uint32, mtime time.Time) {
	t.Helper()
	b := make([]byte, 16)
	copy(b, graph.Magic)
	binary.LittleEndian.PutUint32(b[4:8], v)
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
	writeTileHeader(t, path, graph.FormatVersion, t0)
	if outdated() {
		t.Fatal("a tile in the current format is outdated")
	}
	writeTileHeader(t, path, graph.FormatVersion-1, t0.Add(time.Minute))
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
	writeTileHeader(t, path, graph.FormatVersion-1, t0.Add(2*time.Minute))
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
