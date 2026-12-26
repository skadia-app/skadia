package migrations_test

import (
	"context"
	"slices"
	"testing"

	"google.golang.org/protobuf/encoding/protowire"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// TestMigration_PoisMvt_LeavesOutBarriers reads a tile as the tile server
// role: places keep their layer name and properties, barriers are missing.
func TestMigration_PoisMvt_LeavesOutBarriers(t *testing.T) {
	pool := testdb.OpenOwn(t)
	ctx := context.Background()
	tileServerRole := scopedTileRole(t, ctx, pool)

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, `
		INSERT INTO osm_pois (id, osm_type, osm_id, name, category, type, subtype, ele, geom) VALUES
		 (990000000301, 'N', 990000000301, 'Synthetic Hut',  'accommodation', 'tourism', 'alpine_hut', 1500, ST_SetSRID(ST_MakePoint(10.0105, 47.0105), 4326)),
		 (990000000302, 'N', 990000000302, NULL,             'parking',       'amenity', 'parking',    NULL, ST_SetSRID(ST_MakePoint(10.0110, 47.0110), 4326)),
		 (990000000303, 'N', 990000000303, 'Synthetic Gate', 'barrier',       'barrier', 'gate',       NULL, ST_SetSRID(ST_MakePoint(10.0112, 47.0112), 4326)),
		 (990000000304, 'N', 990000000304, NULL,             'barrier',       'barrier', 'bollard',    NULL, ST_SetSRID(ST_MakePoint(10.0114, 47.0114), 4326))`,
	); err != nil {
		t.Fatalf("insert synthetic osm_pois: %v", err)
	}
	asTileServerRole(ctx, t, tx, tileServerRole)

	const z = 14
	x, y := lonLatToTile(10.0110, 47.0110, z)
	var mvt []byte
	if err := tx.QueryRow(ctx, `SELECT public.pois_mvt($1, $2, $3, '{}'::json)`, z, x, y).Scan(&mvt); err != nil {
		t.Fatalf("pois_mvt as %s: %v", tileServerRole, err)
	}

	var categories []string
	for _, props := range mvtFeatureProps(t, mvt, "pois_mvt") {
		category, _ := props["category"].(string)
		categories = append(categories, category)
		if category != "accommodation" {
			continue
		}
		for key, want := range map[string]any{"name": "Synthetic Hut", "subtype": "alpine_hut"} {
			if props[key] != want {
				t.Errorf("hut property %s = %v, want %v", key, props[key], want)
			}
		}
		for _, key := range []string{"osm_id", "ele"} {
			if props[key] == nil {
				t.Errorf("hut has no property %s", key)
			}
		}
	}
	slices.Sort(categories)
	if want := []string{"accommodation", "parking"}; !slices.Equal(categories, want) {
		t.Errorf("categories in the tile = %v, want %v", categories, want)
	}
	if got, want := mvtFeatureIDs(t, mvt), []uint64{990000000301, 990000000302}; !slices.Equal(got, want) {
		t.Errorf("feature IDs in the tile = %v, want %v", got, want)
	}
}

// A place next to a tile edge belongs to both tiles so that its symbol is not
// cut off. A place further away does not.
func TestMigration_PoisMvt_KeepsPlacesNearTheEdge(t *testing.T) {
	pool := testdb.OpenOwn(t)
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	const z = 14
	x, y := lonLatToTile(10.0110, 47.0110, z)
	// Offsets are fractions of the tile width east of the tile; the buffer is
	// 64 of 4096 units, about 0.016.
	if _, err := tx.Exec(ctx, `
		WITH tile AS (SELECT ST_TileEnvelope($1, $2, $3) AS env)
		INSERT INTO osm_pois (id, osm_type, osm_id, category, type, geom)
		SELECT p.id, 'N', p.id, 'parking', 'amenity',
		       ST_Transform(ST_SetSRID(ST_MakePoint(
		           ST_XMax(env) + p.east * (ST_XMax(env) - ST_XMin(env)),
		           (ST_YMin(env) + ST_YMax(env)) / 2), 3857), 4326)
		  FROM tile, (VALUES (990000000311::bigint, 0.01), (990000000312, 0.03)) AS p(id, east)`, z, x, y); err != nil {
		t.Fatalf("insert synthetic osm_pois: %v", err)
	}
	for tileX, want := range map[int][]uint64{
		x:     {990000000311},
		x + 1: {990000000311, 990000000312},
	} {
		var mvt []byte
		if err := tx.QueryRow(ctx, `SELECT public.pois_mvt($1, $2, $3, '{}'::json)`, z, tileX, y).Scan(&mvt); err != nil {
			t.Fatalf("pois_mvt: %v", err)
		}
		if got := mvtFeatureIDs(t, mvt); !slices.Equal(got, want) {
			t.Errorf("tile %d: feature IDs = %v, want %v", tileX-x, got, want)
		}
	}
}

// mvtFeatureIDs returns the sorted feature IDs of all layers of a vector tile.
func mvtFeatureIDs(t *testing.T, tile []byte) []uint64 {
	t.Helper()
	// each calls fn for every field of a message and fails on malformed input.
	each := func(b []byte, fn func(num protowire.Number, typ protowire.Type, b []byte)) {
		for len(b) > 0 {
			num, typ, n := protowire.ConsumeTag(b)
			if n < 0 {
				t.Fatal("decode vector tile: malformed tag")
			}
			m := protowire.ConsumeFieldValue(num, typ, b[n:])
			if m < 0 {
				t.Fatal("decode vector tile: malformed field")
			}
			fn(num, typ, b[n:n+m])
			b = b[n+m:]
		}
	}
	var ids []uint64
	each(tile, func(num protowire.Number, _ protowire.Type, b []byte) {
		if num != 3 { // layer
			return
		}
		layer, _ := protowire.ConsumeBytes(b)
		each(layer, func(num protowire.Number, _ protowire.Type, b []byte) {
			if num != 2 { // feature
				return
			}
			feature, _ := protowire.ConsumeBytes(b)
			each(feature, func(num protowire.Number, typ protowire.Type, b []byte) {
				if num == 1 && typ == protowire.VarintType {
					id, _ := protowire.ConsumeVarint(b)
					ids = append(ids, id)
				}
			})
		})
	})
	slices.Sort(ids)
	return ids
}
