package tools

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

func TestRouteResolversMapIDs(t *testing.T) {
	t.Run("migrated", func(t *testing.T) {
		checkRouteResolvers(t, "")
	})
	t.Run("imported", func(t *testing.T) {
		checkRouteResolvers(t, `
			ALTER TABLE pg_temp.osm_ways DROP COLUMN id;
			ALTER TABLE pg_temp.osm_routes RENAME COLUMN id TO relation_id;`)
	})
}

func checkRouteResolvers(t *testing.T, layout string) {
	// Each tool opens its own transaction. Keep the temporary tables on one
	// connection and give every local row number a value distinct from osm_id.
	cfg := testdb.Open(t).Config()
	cfg.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(t.Context(), `
		CREATE TEMP TABLE osm_ways (LIKE public.osm_ways);
		CREATE TEMP TABLE osm_routes (LIKE public.osm_routes);
		CREATE TEMP TABLE osm_pois (LIKE public.osm_pois);
		INSERT INTO pg_temp.osm_ways (id, way_id, osm_id, name, highway, geom)
		VALUES (11, 12, 8100000001, 'Zyvora', 'residential', ST_GeomFromText('LINESTRING(34 12,34.02 12)',4326));
		INSERT INTO pg_temp.osm_routes (id, osm_id, name, route, source_region, geom)
		VALUES (21, 8200000002, 'Zyvora', 'hiking', 'a', ST_GeomFromText('MULTILINESTRING((34 12,34 12.02))',4326));
		INSERT INTO pg_temp.osm_routes (id, osm_id, name, route, source_region, geom)
		SELECT i, 8200000002, 'Zyvora', 'hiking', '', ST_GeomFromText('MULTILINESTRING((34 12,34 12.02))',4326)
		FROM generate_series(22,26) i;
		INSERT INTO pg_temp.osm_pois (id, osm_id, osm_type, name, category, type, geom)
		VALUES (31, 8300000003, 'N', 'Zyvora', 'settlement', 'place', ST_SetSRID(ST_Point(34,12),4326));
	`+layout); err != nil {
		t.Fatal(err)
	}
	deps := &Deps{Readonly: pool}
	lat, lng := 12.0, 34.0
	near := &routePoint{Lat: &lat, Lng: &lng}
	box := &routeBBox{MinLat: 11.9, MinLng: 33.9, MaxLat: 12.1, MaxLng: 34.1}
	outside := &routeBBox{MinLat: 14, MinLng: 36, MaxLat: 15, MaxLng: 37}
	for _, scope := range []struct {
		name string
		near *routePoint
		box  *routeBBox
	}{
		{"global", nil, nil}, {"bbox", nil, box}, {"near", near, nil}, {"both", near, box}, {"outside", near, outside},
	} {
		t.Run(scope.name, func(t *testing.T) {
			place := func(kind string, sources ...string) {
				args := resolveRoutePlaceArgs{Query: "Zyvora", Kind: kind, Near: scope.near, BBox: scope.box}
				checkRouteSearch(t, deps, ResolveRoutePlaceTool(), args, "candidates", scope.near != nil, sources)
			}
			feature := func(kind string, sources ...string) {
				args := resolveRouteFeatureArgs{Query: "Zyvora", FeatureKind: kind, Near: scope.near, BBox: scope.box}
				checkRouteSearch(t, deps, ResolveRouteFeatureTool(), args, "features", scope.near != nil, sources)
			}
			if scope.box == outside {
				place("all")
				feature("all")
				return
			}
			place("street", "osm_ways")
			place("place", "osm_pois")
			place("all", "osm_pois", "osm_ways")
			feature("trail", "osm_routes")
			feature("all", "osm_pois", "osm_routes")
		})
	}
}

func checkRouteSearch(t *testing.T, deps *Deps, tool *Tool, args any, key string, near bool, want []string) {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	out, err := tool.ExecuteRead(t.Context(), deps, "resolver-test", raw)
	if err != nil {
		t.Errorf("%s: %v", raw, err)
		return
	}
	var sources []string
	for _, row := range out.(map[string]any)[key].([]map[string]any) {
		sources = append(sources, stringValue(row["source"]))
		checkRouteCandidate(t, row, near)
	}
	slices.Sort(sources)
	if !slices.Equal(sources, want) {
		t.Errorf("%s: sources %v, want %v", raw, sources, want)
	}
}

func checkRouteCandidate(t *testing.T, row map[string]any, near bool) {
	t.Helper()
	source := stringValue(row["source"])
	osmID := map[string]string{"osm_ways": "8100000001", "osm_routes": "8200000002", "osm_pois": "8300000003"}[source]
	id := osmID
	if source == "osm_pois" {
		id = "31"
	}
	if row["source_id"] != id || row["source_osm_id"] != osmID {
		t.Errorf("%s: IDs = %v, %v, want %s, %s", source, row["source_id"], row["source_osm_id"], id, osmID)
	}
	token := stringValue(row["ref"])
	ref, err := decodeRouteResolverRef(token)
	routeResolverRefCache.Delete(strings.TrimPrefix(token, routeRefPrefix))
	if err != nil || ref.Source != source || ref.SourceID != id || ref.SourceOSMID != osmID {
		t.Errorf("%s: unexpected reference %+v, %v", source, ref, err)
	}
	if near && row["distance_m"] != float64(0) || !near && row["distance_m"] != nil {
		t.Errorf("%s: distance = %v with near=%t", source, row["distance_m"], near)
	}
}

func TestRouteFeatureRanksMatchingRowsBeforeLimit(t *testing.T) {
	ctx := t.Context()
	tx, err := testdb.Open(t).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `
		CREATE TEMP TABLE osm_routes (LIKE public.osm_routes);
		INSERT INTO osm_routes(id,osm_id,name,ref,route,distance,geom,source_region)
		SELECT i,1,'Zyvora Path',NULL,'hiking',99,ST_GeomFromText('MULTILINESTRING((1 1,1 2))',4326),''
		FROM generate_series(1,5)i;
		INSERT INTO osm_routes(id,osm_id,name,ref,route,distance,geom,source_region) VALUES
		(6,1,'Near','Zyvora','foot',2,ST_GeomFromText('MULTILINESTRING((2 1,2 2))',4326),'a'),
		(7,1,'Far','Zyvora','running',1,ST_GeomFromText('MULTILINESTRING((3 1,3 5))',4326),'a'),
		(8,1,'Long','Zyvora','bicycle',1,ST_GeomFromText('MULTILINESTRING((2 1,2 3))',4326),'b'),
		(9,1,'Alpha','Zyvora','mtb',3,ST_GeomFromText('MULTILINESTRING((2 1,2 3))',4326),'b'),
		(10,2,'Zyvora Trail',NULL,'foot',4,ST_GeomFromText('MULTILINESTRING((5 1,5 2))',4326),'a'),
		(11,1,'Zyvora',NULL,'ski',5,ST_GeomFromText('MULTILINESTRING((1 1,1 6))',4326),'a')`); err != nil {
		t.Fatal(err)
	}
	near := &routePoint{Lat: new(1.0), Lng: new(1.0)}
	for _, tc := range []struct {
		near          *routePoint
		box           *routeBBox
		name, kind    string
		length, count int
	}{
		{near, nil, "Alpha", "mtb", 3000, 2},
		{nil, nil, "Far", "running", 1000, 2},
		{near, &routeBBox{MinLat: 0.9, MaxLat: 1.1, MinLng: 0.9, MaxLng: 1.1}, "Zyvora Path", "hiking", 99000, 1},
	} {
		sql, args := buildResolveRouteFeatureSQL("Zyvora", "trail", tc.near, tc.box, 2)
		var name, kind string
		var length, count, distinct int
		err = tx.QueryRow(ctx, `WITH hits AS (`+sql+`)
			SELECT name,subtype,length_m::int,(SELECT count(*) FROM hits),(SELECT count(DISTINCT source_id) FROM hits)
			FROM hits WHERE source_id='1'`, args...).Scan(&name, &kind, &length, &count, &distinct)
		if err != nil || name != tc.name || kind != tc.kind || length != tc.length || count != tc.count || distinct != count {
			t.Fatalf("got %q %q %d, rows=%d distinct=%d, want %+v: %v", name, kind, length, count, distinct, tc, err)
		}
	}
}
