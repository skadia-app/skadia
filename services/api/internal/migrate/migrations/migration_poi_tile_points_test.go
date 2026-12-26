package migrations_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/paulmach/orb"
	"github.com/paulmach/orb/encoding/mvt"

	"github.com/skadia-app/skadia/services/api/internal/osm/pois"
)

// At the prime meridian the same symbol must be present in both buffers.
// The asymmetric outline would put its centroid east of the shared edge.
func TestMigration_PoiTilePoints_OneLocation(t *testing.T) {
	ctx := t.Context()
	tx, err := migrationTestPool(t).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `
        INSERT INTO osm_pois(id,osm_id,osm_type,name,category,type,tags,geom)
        VALUES (990000000320,320,'W','Zzfork','gastronomy','amenity','{"access":"private"}',
        ST_GeomFromText('POLYGON((-0.001 0.008,0.008 0.008,0.008 0.009,0.001 0.009,0.001 0.014,-0.001 0.014,-0.001 0.008))',4326))`); err != nil {
		t.Fatal(err)
	}
	const z = 14
	x, y := lonLatToTile(0, 0.011, z)
	var left orb.Point
	for _, dx := range []int{-1, 0} {
		var tile []byte
		if err := tx.QueryRow(ctx, `SELECT public.pois_mvt($1,$2,$3,'{}')`, z, x+dx, y).Scan(&tile); err != nil {
			t.Fatal(err)
		}
		layers, err := mvt.Unmarshal(tile)
		if err != nil || len(layers) != 1 || layers[0].Name != "pois_mvt" || len(layers[0].Features) != 1 {
			t.Fatalf("tile %d: %v, %v", dx, layers, err)
		}
		geom := layers[0].Features[0].Geometry
		point, ok := geom.(orb.Point)
		if !ok {
			t.Errorf("tile %d: got %T, want one point", dx, geom)
			continue
		}
		point[0] += float64(dx) * float64(layers[0].Extent)
		if dx == -1 {
			left = point
		}
		if point[0] != 0 || point != left {
			t.Errorf("edge point %v vs %v", point, left)
		}
	}
}

func TestMigration_PoiTilePoints_Parking(t *testing.T) {
	ctx := t.Context()
	tx, err := migrationTestPool(t).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `
        INSERT INTO osm_pois(id,osm_id,osm_type,category,type,tags,geom)
        SELECT 990000000330 + i,i,'W','parking','amenity',tags,ST_MakeEnvelope(20.001,20.001,20.002,20.002,4326)
        FROM (VALUES (1,'{"access":"private"}'::jsonb),(2,'{"access":"no"}'),(3,NULL),(4,'{"access":"customers"}'),(5,'{}')) p(i,tags)`); err != nil {
		t.Fatal(err)
	}
	x, y := lonLatToTile(20.0015, 20.0015, 14)
	var tile []byte
	if err := tx.QueryRow(ctx, `SELECT public.pois_mvt(14,$1,$2,'{}')`, x, y).Scan(&tile); err != nil {
		t.Fatal(err)
	}
	if got := mvtFeatureIDs(t, tile); !slices.Equal(got, []uint64{990000000333, 990000000334, 990000000335}) {
		t.Errorf("visible parking IDs %v", got)
	}
}

func TestMigration_PoiTilePoints_RoundTrip(t *testing.T) {
	up, down := migrationSQLFilesByTopic(t, "poi_tile_points")
	ctx := t.Context()
	tx, err := migrationTestPool(t).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var acl string
	for i, statement := range []string{"", up, down, up} {
		if statement != "" {
			if _, err := tx.Exec(ctx, statement); err != nil {
				t.Fatal(err)
			}
		}
		var body, grants string
		var secured bool
		if err := tx.QueryRow(ctx, `
            SELECT prosrc, proacl::text, prosecdef AND proconfig @> ARRAY['search_path=pg_catalog, public, pg_temp']
            FROM pg_proc WHERE oid='public.pois_mvt(integer,integer,integer,json)'::regprocedure`).Scan(&body, &grants, &secured); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			acl = grants
		}
		if !secured || grants != acl {
			t.Errorf("step %d: security %t, grants %q, want %q", i, secured, grants, acl)
		}
		if i == 2 {
			if !strings.Contains(readMigrationSQL(t, "*_pois_mvt.up.sql"), body) {
				t.Error("down did not restore original function")
			}
			continue
		}
		for _, clause := range []string{pois.PointSQL, pois.VisibleParkingSQL} {
			if !strings.Contains(body, clause) {
				t.Errorf("step %d: missing %s", i, clause)
			}
		}
	}
}
