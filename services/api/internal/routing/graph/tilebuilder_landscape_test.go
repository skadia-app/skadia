package graph

import (
	"context"
	"testing"

	"github.com/paulmach/orb"

	"github.com/skadia-app/skadia/services/api/internal/database/testdb"
)

// fixedCoverage returns the same landscape values for every way.
type fixedCoverage struct{ data CoverageData }

func (f fixedCoverage) SampleWay(orb.LineString) CoverageData   { return f.data }
func (fixedCoverage) PreloadTile(context.Context, uint32) error { return nil }

// A tile takes its landscape values from the coverage reader and the route
// membership and OSM tags from the database. Values in the landscape columns
// of osm_ways do not reach the tile, with or without a reader.
func TestBuildTileTakesLandscapeFromCoverageOnly(t *testing.T) {
	pool := testdb.Open(t)
	ctx := context.Background()
	const road, trail = int64(-876543301), int64(-876543302)
	// Two connected ways in an otherwise empty ocean tile.
	if _, err := pool.Exec(ctx, `
		INSERT INTO osm_ways (osm_id, highway, geom, surface, sac_scale, via_ferrata_scale,
			is_cycleroute, cycleroute_network, is_hikeroute, hikeroute_network,
			forest_pct, noise_score, traffic_class, protected_area, landuse_class, urbanization, river_proximity)
		VALUES
			($1, 'primary', ST_GeomFromText('LINESTRING(-123.52 -47.5, -123.5 -47.5)', 4326), 'asphalt', NULL, NULL,
				true, 'ncn', false, NULL, 99, 99, 6, 3, 7, 255, 255),
			($2, 'path', ST_GeomFromText('LINESTRING(-123.5 -47.5, -123.48 -47.5)', 4326), 'gravel', 'mountain_hiking', '3',
				false, NULL, true, 'rwn', NULL, NULL, NULL, NULL, NULL, NULL, NULL)`, road, trail); err != nil {
		t.Fatalf("insert ways: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM osm_ways WHERE osm_id IN ($1, $2)`, road, trail)
	})
	tileID := TileIDFromCoord(-47.5, -123.5)

	measured := CoverageData{
		ForestPct: 40, ProtectedArea: 1, LanduseClass: 2, NoiseScore: 30,
		Urbanization: 70, RiverProximity: 120, TrafficPopulate: 20,
	}

	type landscape struct {
		forest, noise, traffic, protected, landuse, urban, river uint8
	}
	// Urbanization 70 and river proximity 120 fall into classes 4 and 5. The
	// populate value 20 gives a primary road traffic class 3; a path has none.
	fromCoverage := map[int64]landscape{
		road:  {forest: 40, noise: 30, traffic: 3, protected: 1, landuse: 2, urban: 4, river: 5},
		trail: {forest: 40, noise: 30, traffic: 0, protected: 1, landuse: 2, urban: 4, river: 5},
	}

	for _, tc := range []struct {
		name     string
		coverage CoverageReader
		want     map[int64]landscape
	}{
		{"coverage reader", fixedCoverage{measured}, fromCoverage},
		{"no reader", nil, map[int64]landscape{road: {}, trail: {}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res, err := BuildTile(ctx, pool, tileID, t.TempDir(), nil, tc.coverage, nil)
			if err != nil {
				t.Fatalf("BuildTile: %v", err)
			}
			g, err := Deserialize(res.FilePath)
			if err != nil {
				t.Fatalf("Deserialize: %v", err)
			}
			seen := map[int64]int{}
			for e := range g.EdgeCount {
				osmID := g.OSMIDPool[g.EdgeOSMIdx[e]]
				seen[osmID]++
				t1, t2 := g.EdgeTags1[e], g.EdgeTags2[e]
				got := landscape{
					forest: DecodeForestPct(t2), noise: DecodeNoiseScore(t2), traffic: DecodeTrafficClass(t2),
					protected: DecodeProtectedArea(t2), landuse: DecodeLanduseClass(t2),
					urban: DecodeUrbanization(t2), river: DecodeRiverProximity(t2),
				}
				if got != tc.want[osmID] {
					t.Errorf("way %d: landscape = %+v, want %+v", osmID, got, tc.want[osmID])
				}
				switch osmID {
				case road:
					if HighwayName(DecodeHighway(t1)) != "primary" || SurfaceName(DecodeSurface(t1)) != "asphalt" ||
						!DecodeIsCycleroute(t2) || DecodeCyclerouteNetwork(t2) != routeNetworkEnum["ncn"] ||
						DecodeIsHikeroute(t2) || DecodeHikerouteNetwork(t2) != 0 {
						t.Errorf("road: tags %#x %#x, want a primary asphalt road on a national cycle route", t1, t2)
					}
				case trail:
					if HighwayName(DecodeHighway(t1)) != "path" || SurfaceName(DecodeSurface(t1)) != "gravel" ||
						SacScaleShort(DecodeSacScale(t1)) != "T2" ||
						ViaFerrataScaleShort(DecodeViaFerrataScale(t2)) != "K3" ||
						!DecodeIsHikeroute(t2) || DecodeHikerouteNetwork(t2) != routeNetworkEnum["rwn"] ||
						DecodeIsCycleroute(t2) || DecodeCyclerouteNetwork(t2) != 0 {
						t.Errorf("trail: tags %#x %#x, want a graded T2 gravel path on a regional hiking route", t1, t2)
					}
				default:
					t.Errorf("unexpected way %d in the tile", osmID)
				}
			}
			if seen[road] == 0 || seen[trail] == 0 {
				t.Fatalf("edges per way = %v, want both ways", seen)
			}
		})
	}
}
