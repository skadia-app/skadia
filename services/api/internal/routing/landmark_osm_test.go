package routing

import (
	"context"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/routing/graph"
)

// TestSnapOSMLandmarksToGraph requires real tile files on disk.
// Covered by E2E landmark rebuild test (Task 10).

func TestBBoxFromTiles(t *testing.T) {
	tiles := []graph.TileScanResult{{
		TileID: 1, NodeCount: 3,
		NodeLats: []int32{460000000, 470000000, 480000000},
		NodeLons: []int32{100000000, 110000000, 120000000},
		NodeEles: []int32{100, 200, 300},
	}}
	south, west, north, east := BBoxFromTiles(tiles)
	if south != 46.0 || north != 48.0 || west != 10.0 || east != 12.0 {
		t.Errorf("BBox = (%f,%f,%f,%f), want (46,10,48,12)", south, west, north, east)
	}
}

func TestPOICrossingSeedsKeepNodeAndWay(t *testing.T) {
	pool := testdb.Open(t)
	if _, err := pool.Exec(t.Context(), `INSERT INTO osm_pois(osm_id,osm_type,name,category,type,ele,geom)
		VALUES (9811009,'N','Zznorth','pass','natural',1500,ST_Point(22,22,4326)),
		       (9811009,'W','Zzsouth','pass','natural',1400,ST_MakeEnvelope(20,20,21,21,4326))`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), "DELETE FROM osm_pois WHERE osm_id=9811009") })
	if rows, err := SelectCrossingSeedsSQL(t.Context(), pool, 19, 19, 25, 25); err != nil || len(rows) != 2 {
		t.Fatalf("crossing seeds: %+v, %v", rows, err)
	}
}
