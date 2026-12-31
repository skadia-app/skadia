package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
	"github.com/skadia-app/skadia/services/api/internal/database/testdb/strict"
	"github.com/skadia-app/skadia/services/api/internal/geosearch"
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

// routeMapHits runs the search over temporary tables with the given rows and
// returns "name@distance" of the hits in their order.
func routeMapHits(t *testing.T, rows string, sources []string, near *geosearch.Point, box *routeBBox, limit int) []string {
	t.Helper()
	ctx := t.Context()
	tx, err := testdb.Open(t).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `
		CREATE TEMP TABLE osm_ways (LIKE public.osm_ways);
		CREATE TEMP TABLE osm_routes (LIKE public.osm_routes);
		CREATE TEMP TABLE osm_pois (LIKE public.osm_pois);`+rows); err != nil {
		t.Fatal(err)
	}
	sql, args := buildRouteMapSearchSQL("Zyvora", sources, near, box, limit)
	found, err := tx.Query(ctx, `SELECT name, object_kind, geometry_kind, round(distance_m)::bigint, round(length_m)::bigint FROM (`+sql+`) hits`, args...)
	if err != nil {
		t.Fatal(err)
	}
	hits, err := pgx.CollectRows(found, func(row pgx.CollectableRow) (string, error) {
		var name, object, geometry string
		var distance, length *int64
		if err := row.Scan(&name, &object, &geometry, &distance, &length); err != nil {
			return "", err
		}
		hit := name + " " + object + " " + geometry
		if distance != nil {
			hit += fmt.Sprintf(" @%d", *distance)
		}
		if length != nil {
			hit += fmt.Sprintf(" long %d", *length)
		}
		return hit, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return hits
}

func TestRouteMapSearchMergesOnlyEqualRows(t *testing.T) {
	// Five regions hold the same relation. Two more hold a clipped geometry
	// and another name, so nobody can say which row is right.
	rows := `
		INSERT INTO osm_routes(id,osm_id,name,route,distance,geom,source_region)
		SELECT i,1,'Zyvora','hiking',99,ST_GeomFromText('MULTILINESTRING((34 12,34 13))',4326),'r'||i FROM generate_series(1,5) i;
		INSERT INTO osm_routes(id,osm_id,name,route,distance,geom,source_region) VALUES
		(6,1,'Zyvora','hiking',99,ST_GeomFromText('MULTILINESTRING((34 12,34 12.5))',4326),'r6'),
		(7,1,'Zyvora East','hiking',99,ST_GeomFromText('MULTILINESTRING((34 12,34 13))',4326),'r7');`
	want := []string{"Zyvora relation line long 99000", "Zyvora relation line long 99000", "Zyvora East relation line long 99000"}
	if got := routeMapHits(t, rows, []string{trailHitsSQL}, nil, nil, 10); !slices.Equal(got, want) {
		t.Errorf("hits = %q, want %q", got, want)
	}
}

func TestRouteMapSearchKeepsObjectsWithTheSameNumberApart(t *testing.T) {
	rows := `
		INSERT INTO osm_pois(id,osm_id,osm_type,name,category,type,geom) VALUES
		(1,7,'N','Zyvora','hut','x',ST_SetSRID(ST_Point(34,12),4326)),
		(2,7,'W','Zyvora','hut','x',ST_SetSRID(ST_Point(34,12),4326)),
		(3,7,'N','Zyvora','hut','x',ST_SetSRID(ST_Point(34,12),4326));`
	got := routeMapHits(t, rows, []string{poiHitsSQL("")}, nil, nil, 10)
	if want := []string{"Zyvora node point", "Zyvora way point"}; !slices.Equal(got, want) {
		t.Errorf("hits = %q, want %q", got, want)
	}
}

func TestRouteMapSearchRanksByTheDistanceOfTheObject(t *testing.T) {
	// The first street touches the point, although its middle lies far away.
	rows := `
		INSERT INTO osm_ways(id,way_id,osm_id,name,highway,geom) VALUES
		(1,1,1,'Zyvora Long','track',ST_GeomFromText('LINESTRING(34 12,35 12)',4326)),
		(2,2,2,'Zyvora','track',ST_GeomFromText('LINESTRING(34 12.00002,34 12.0001)',4326));`
	near := &geosearch.Point{Lat: 12, Lng: 34}
	got := routeMapHits(t, rows, []string{streetHitsSQL}, near, nil, 1)
	if len(got) != 1 || !strings.HasPrefix(got[0], "Zyvora Long way line @0 ") {
		t.Errorf("hits = %q, want the touching street alone", got)
	}
	got = routeMapHits(t, rows, []string{streetHitsSQL}, near, nil, 2)
	if len(got) != 2 || !strings.HasPrefix(got[1], "Zyvora way line @2 ") {
		t.Errorf("hits = %q, want the street two metres away second", got)
	}
}

func TestRouteMapSearchBoxMeetsTheGeometry(t *testing.T) {
	// The extent of the bent line covers the box, the line itself does not
	// touch it. A line that starts in the box belongs to it although its
	// middle lies outside, and so does a point on the edge.
	rows := `
		INSERT INTO osm_ways(id,way_id,osm_id,name,highway,geom) VALUES
		(1,1,1,'Zyvora Bend','track',ST_GeomFromText('LINESTRING(34 12,35 12,35 13)',4326)),
		(2,2,2,'Zyvora Pass','track',ST_GeomFromText('LINESTRING(34.3 12.6,40 12.6)',4326));
		INSERT INTO osm_pois(id,osm_id,osm_type,name,category,type,geom) VALUES
		(1,1,'N','Zyvora Edge','hut','x',ST_SetSRID(ST_Point(34.2,12.6),4326)),
		(2,2,'N','Zyvora Out','hut','x',ST_SetSRID(ST_Point(34.1999,12.6),4326));`
	box := &routeBBox{MinLat: 12.5, MinLng: 34.2, MaxLat: 12.8, MaxLng: 34.5}
	got := routeMapHits(t, rows, []string{streetHitsSQL, poiHitsSQL("")}, nil, box, 10)
	if want := []string{"Zyvora Edge node point", "Zyvora Pass way line long 619326"}; !slices.Equal(got, want) {
		t.Errorf("hits = %q, want %q", got, want)
	}
	single := &routeBBox{MinLat: 12.6, MinLng: 34.2, MaxLat: 12.6, MaxLng: 34.2}
	got = routeMapHits(t, rows, []string{poiHitsSQL("")}, nil, single, 10)
	if want := []string{"Zyvora Edge node point"}; !slices.Equal(got, want) {
		t.Errorf("hits in a box without extent = %q, want %q", got, want)
	}
}

// One match shown because of the limit is not one match in the map.
func TestRouteMapSearchTellsWhenMatchesAreLeftOut(t *testing.T) {
	cfg := testdb.Open(t).Config()
	cfg.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(t.Context(), `
		CREATE TEMP TABLE osm_ways (LIKE public.osm_ways);
		INSERT INTO pg_temp.osm_ways(id,way_id,osm_id,name,highway,geom)
		SELECT i,i,i,'Zyvora','track',ST_SetSRID(ST_MakeLine(ST_Point(34+i,12),ST_Point(34+i,12.1)),4326) FROM generate_series(1,2) i`); err != nil {
		t.Fatal(err)
	}
	for limit, more := range map[string]bool{"1": true, "2": false} {
		out, err := executeResolveRoutePlace(t.Context(), &Deps{Readonly: pool}, "resolver-test", json.RawMessage(`{"query":"Zyvora","kind":"street","limit":`+limit+`}`))
		if err != nil {
			t.Fatal(err)
		}
		result := out.(map[string]any)
		if result["ambiguous"] != true || (result["more_matches"] == true) != more {
			t.Errorf("limit %s: ambiguous %v, more_matches %v", limit, result["ambiguous"], result["more_matches"])
		}
	}
}

func TestUserLocationsNearestFirstBeforeTheLimit(t *testing.T) {
	owner := testdb.Open(t)
	user, other := insertActivityToolUser(t, owner), insertActivityToolUser(t, owner)
	if _, err := owner.Exec(t.Context(), `
		INSERT INTO tags (user_id, name, category, lat, lng) VALUES
		($1, 'Zyvora A', 'standort', 12.0018, 34), ($1, 'Zyvora Z', 'standort', 12.00002, 34),
		($1, 'Zyvora Lost', 'standort', NULL, NULL), ($2, 'Zyvora Foreign', 'standort', 12, 34)`, user, other); err != nil {
		t.Fatal(err)
	}
	pool, accounts := strict.Open(t)
	db := &database.DB{Pool: pool, Accounts: accounts}
	deps := readerDeps(t, db)
	for name, search := range map[string]struct {
		execute func(context.Context, *Deps, string, json.RawMessage) (any, error)
		args    string
	}{
		"resolve_user_location": {executeResolveUserLocation, `{"query":"Zyvora","near":{"lat":12,"lng":34},"limit":1}`},
		"geocode_place":         {executeGeocodePlace, `{"query":"Zyvora","sources":"user_locations","near":{"lat":12,"lng":34},"limit":1}`},
	} {
		out, err := search.execute(t.Context(), deps, user, json.RawMessage(search.args))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		result := out.(map[string]any)
		rows := result["candidates"].([]map[string]any)
		if len(rows) != 1 || rows[0]["name"] != "Zyvora Z" || result["ambiguous"] != true || result["more_matches"] != true {
			t.Errorf("%s = %v, want the nearest place and a hint at the other", name, result)
		}
	}
}
