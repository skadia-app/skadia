package handler

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/dem"
	"github.com/skadia-app/skadia/services/api/internal/geodata"
)

// The outdated cell counts are reused while nothing the database holds
// changed; a geodata.version bump, a changed cell row or a changed policy
// computes them again.
func TestGeodataView_OutdatedCountsAreCachedPerVersion(t *testing.T) {
	e := newGeoTestEnv(t)
	ctx := context.Background()
	e.create("liechtenstein", "osm_data", "elevation", "coverage", "routing_badrouter")
	e.settle("liechtenstein")
	tiles := geodata.CellIDsFor(geodata.KindRoutingTile, geodata.RegionBBox(mustRegion(t, "liechtenstein")))
	e.seedGeoArtifacts(geodata.KindRoutingTile, tiles...)
	cur, err := geodata.InputVersions(ctx, e.tx, e.h.versionEnv(geodata.Policy{}), geodata.KindRoutingTile, tiles, mustAreas(t, e))
	if err != nil {
		t.Fatal(err)
	}
	if err := geodata.SetInputVersions(ctx, e.tx, geodata.KindRoutingTile, cur); err != nil {
		t.Fatal(err)
	}
	outdated := func() int {
		t.Helper()
		return e.area("liechtenstein").FeaturesStatus["routing_badrouter"].CellsOutdated
	}
	if n := outdated(); n != 0 {
		t.Fatalf("current tiles: %d outdated", n)
	}

	// An elevation file appears on disk: the key does not see it, the
	// counts stay until the next bump.
	parts := strings.SplitN(tiles[0], "_", 2)
	lat, _ := strconv.Atoi(parts[0])
	lon, _ := strconv.Atoi(parts[1])
	hgt := filepath.Join(e.dirs.DEM, "glo30", dem.HGTCell{Lat: lat, Lon: lon}.FileName())
	if err := os.MkdirAll(filepath.Dir(hgt), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hgt, []byte("hgt"), 0o644); err != nil {
		t.Fatal(err)
	}
	if n := outdated(); n != 0 {
		t.Fatalf("counts not reused: %d outdated", n)
	}
	if _, err := geodata.BumpVersion(ctx, e.tx); err != nil {
		t.Fatal(err)
	}
	if n := outdated(); n == 0 {
		t.Fatal("a version bump did not compute the counts again")
	}

	// Changed cell rows are seen without a bump: the tiles store the
	// versions with the new elevation file.
	cur, err = geodata.InputVersions(ctx, e.tx, e.h.versionEnv(geodata.Policy{}), geodata.KindRoutingTile, tiles, mustAreas(t, e))
	if err != nil {
		t.Fatal(err)
	}
	if err := geodata.SetInputVersions(ctx, e.tx, geodata.KindRoutingTile, cur); err != nil {
		t.Fatal(err)
	}
	if n := outdated(); n != 0 {
		t.Fatalf("changed cell rows: %d outdated", n)
	}
}

func TestOutdatedCountCache(t *testing.T) {
	c := &outdatedCountCache{}
	t0 := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	counts := map[geodata.CellKind]cellCounts{geodata.KindRoutingTile: {outdated: 2, olderContent: 1}}
	c.put("k1", map[string]map[geodata.CellKind]cellCounts{"a": counts}, t0)
	if got, ok := c.get("k1", "a", t0.Add(time.Minute)); !ok || got[geodata.KindRoutingTile] != counts[geodata.KindRoutingTile] {
		t.Fatalf("hit = %v %v", got, ok)
	}
	if _, ok := c.get("k1", "b", t0); ok {
		t.Fatal("hit for an area never computed")
	}
	if _, ok := c.get("k2", "a", t0); ok {
		t.Fatal("hit under another key")
	}
	if _, ok := c.get("k1", "a", t0.Add(outdatedCacheMaxAge)); ok {
		t.Fatal("hit after the maximum age")
	}
	c.put("k2", map[string]map[geodata.CellKind]cellCounts{"b": counts}, t0)
	if _, ok := c.get("k2", "a", t0); ok {
		t.Fatal("an entry of the old key survived the new key")
	}
}

// The key of the outdated counts follows every write of an area (its
// updated_at) and every change of a cell row that the counts read, and
// stays the same otherwise, also when only the cleanup mark of a cell
// changes.
func TestGeodataView_OutdatedKey(t *testing.T) {
	e := newGeoTestEnv(t)
	ctx := context.Background()
	e.create("liechtenstein", "osm_data", "elevation")
	tiles := geodata.CellIDsFor(geodata.KindDEMCell, geodata.RegionBBox(mustRegion(t, "liechtenstein")))
	e.seedGeoArtifacts(geodata.KindDEMCell, tiles...)
	key := func() string {
		t.Helper()
		k, err := outdatedKey(ctx, e.tx, geodata.Policy{}, mustAreas(t, e))
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := e.tx.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	k0 := key()
	if key() != k0 {
		t.Fatal("key changed without a write")
	}
	exec(`UPDATE geo_artifacts SET cleanup_requested_at = now() WHERE kind = $1 AND cell = $2`, geodata.KindDEMCell, tiles[0])
	if key() != k0 {
		t.Fatal("key changed with the cleanup mark")
	}
	exec(`UPDATE geo_areas SET updated_at = updated_at + interval '1 second' WHERE id = 'liechtenstein'`)
	k1 := key()
	if k1 == k0 {
		t.Fatal("key kept after an area write")
	}
	exec(`UPDATE geo_artifacts SET input_version = 'v-test' WHERE kind = $1 AND cell = $2`, geodata.KindDEMCell, tiles[0])
	k2 := key()
	if k2 == k1 {
		t.Fatal("key kept after a stored version changed")
	}
	exec(`UPDATE geo_artifacts SET state = 'empty' WHERE kind = $1 AND cell = $2`, geodata.KindDEMCell, tiles[0])
	k3 := key()
	if k3 == k2 {
		t.Fatal("key kept after a cell state changed")
	}
	if k, err := outdatedKey(ctx, e.tx, geodata.Policy{BRouterMode: geodata.BRouterModeBuild}, mustAreas(t, e)); err != nil || k == k3 {
		t.Fatalf("key with another segment mode: %v", err)
	}
}
