package enrichment

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/paulmach/orb"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestSegmentWayMatchesKeepOrderAndCoverage(t *testing.T) {
	ctx := t.Context()
	cfg := testdb.Open(t).Config()
	cfg.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	_, err = pool.Exec(ctx, `CREATE TEMP TABLE osm_ways (
 highway text, geom geometry(LineString,4326), surface text, sac_scale text, mtb_scale text, length_m float8, tags jsonb);
 INSERT INTO osm_ways(highway,geom,surface,length_m) VALUES
 ('path',ST_GeomFromText('LINESTRING(1 2,1.001 2)',4326),'asphalt',120),
 ('path',ST_GeomFromText('LINESTRING(1 3,1.001 3)',4326),'gravel',80),
 ('construction',ST_GeomFromText('LINESTRING(1 4,1.001 4)',4326),NULL,10);
 INSERT INTO osm_ways(highway,geom,length_m,tags) VALUES
 ('pedestrian',ST_GeomFromText('LINESTRING(1 5,1.001 5,1.001 5.001,1 5)',4326),400,'{"area":"yes"}');`)
	if err != nil {
		t.Fatal(err)
	}
	db := &database.DB{Pool: pool}
	got, coverage, err := matchEdgesViaPostGIS(ctx, db, []orb.Point{{1, 3}, {1, 4}, {1, 2}, {1, 3}, {1, 5}})
	if err != nil {
		t.Fatal(err)
	}
	if coverage != 0.6 || len(got) != 3 || got[0].lengthM != 80 || got[1].lengthM != 120 || got[2] != got[0] || got[0].surfaceID == got[1].surfaceID {
		t.Fatalf("samples=%+v coverage=%v", got, coverage)
	}
	pool.Close()
	if _, _, err := matchEdgesViaPostGIS(ctx, db, []orb.Point{{1, 2}, {1, 3}}); err == nil {
		t.Fatal("database failure treated as missing ways")
	}
}
