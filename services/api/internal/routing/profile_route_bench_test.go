package routing

import (
	"context"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/routing/graph"
)

const profileBenchmarkSide = 32

// Keep a connected paved backbone in the mixed graph, with alternative
// unpaved and blocked ways and secondary-tag enrichment in its interior.
// This is an invented, deterministic graph; setup is outside the timer.
func profileBenchmarkGrid(mixed bool) *graph.Graph {
	g := makeGridGraph(profileBenchmarkSide, profileBenchmarkSide, false)
	wayIndices := map[int64]uint32{}
	g.OSMIDPool = nil
	for from := range g.NodeCount {
		row, col := from/profileBenchmarkSide, from%profileBenchmarkSide
		if mixed {
			g.NodeEle[from] += int32(2*row + 3*(col%5))
		}
		for edge := g.Offsets[from]; edge < g.Offsets[from+1]; edge++ {
			to := g.Targets[edge]
			lo, hi := min(from, to), max(from, to)
			vertical := lo/profileBenchmarkSide != hi/profileBenchmarkSide
			if vertical {
				g.EdgeDist[edge] = 11100
			} else {
				g.EdgeDist[edge] = 7600
			}
			// Give both directions of each synthetic way the same distinct identity.
			wayID := int64(lo)*int64(g.NodeCount) + int64(hi) + 1
			index, ok := wayIndices[wayID]
			if !ok {
				index = uint32(len(g.OSMIDPool))
				wayIndices[wayID] = index
				g.OSMIDPool = append(g.OSMIDPool, wayID)
			}
			g.EdgeOSMIdx[edge] = index
			raw := graph.RawTags{Highway: "path", Surface: "compacted"}
			var enrichment graph.RawEnrichment
			if mixed {
				raw = graph.RawTags{Highway: "residential", Surface: "asphalt"}
				if !vertical {
					raw.Highway = "cycleway"
					if lo/profileBenchmarkSide%4 != 0 {
						switch lo % 4 {
						case 0:
							raw = graph.RawTags{Highway: "path", Surface: "dirt", SacScale: "mountain_hiking", MtbScale: "1", TrailVisibility: "intermediate"}
						case 1:
							raw = graph.RawTags{Highway: "track", Surface: "gravel", Tracktype: "grade2", TrailVisibility: "good"}
						case 2:
							raw = graph.RawTags{Highway: "footway", Surface: "grass", Access: "private"}
						case 3:
							raw = graph.RawTags{Highway: "steps", Surface: "rock", SacScale: "demanding_alpine_hiking", TrailVisibility: "bad"}
						}
					}
				}
				enrichment = graph.RawEnrichment{ForestPct: int(20 + lo%71), NoiseScore: int(10 + lo%61), TrafficClass: int(1 + lo%6), ProtectedArea: int(lo % 4), IsCycleroute: lo%3 == 0, IsHikeroute: lo%5 == 0}
			}
			g.EdgeTags1[edge] = graph.EncodeOSMTags(&raw)
			g.EdgeTags2[edge] = graph.EncodeEdgeTags2(&raw, &enrichment)
		}
	}
	return g
}

// Benchmark the real cost evaluator within complete route searches, not the
// constant-cost evaluator used by the general grid benchmarks.
func BenchmarkRouteWithProfile(b *testing.B) {
	for _, tc := range []struct {
		name    string
		profile ProfileConfig
		mixed   bool
	}{
		{"hiking/plain", ProfileConfig{Profile: "hiking"}, false},
		{"hiking/mixed", ProfileConfig{Profile: "hiking", WetWeather: new(true), MaxTrailVisibility: new(3), TrailVisibilityPenalty: new(float32(.37))}, true},
		{"mtb/mixed", ProfileConfig{Profile: "mtb", WetWeather: new(true), MaxTrailVisibility: new(3), TrailVisibilityPenalty: new(float32(.37))}, true},
		{"road/mixed", ProfileConfig{Profile: "road"}, true},
	} {
		b.Run(tc.name, func(b *testing.B) {
			cfg, err := BuildCostConfig(tc.profile)
			if err != nil {
				b.Fatal(err)
			}
			g := profileBenchmarkGrid(tc.mixed)
			r := newTestRouter(g)
			last := g.NodeCount - 1
			req := RouteRequest{FromLat: float64(g.NodeLat[0]) / 1e7, FromLon: float64(g.NodeLon[0]) / 1e7, ToLat: float64(g.NodeLat[last]) / 1e7, ToLon: float64(g.NodeLon[last]) / 1e7}
			ctx := context.Background()
			warm, err := r.Route(ctx, req, cfg)
			if err != nil {
				b.Fatal(err)
			}
			expansions := warm.PassStats.Pass0Expansions + warm.PassStats.Pass1Expansions
			if warm.DistanceM <= 0 || expansions == 0 {
				b.Fatalf("expected a complete route search, got distance %g and %d expansions", warm.DistanceM, expansions)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if _, err := r.Route(ctx, req, cfg); err != nil {
					b.Fatal(err)
				}
			}
			b.StopTimer()
			// Compare the same search workload and result across revisions.
			b.ReportMetric(warm.Cost, "route-cost")
			b.ReportMetric(warm.DistanceM, "route-m")
			b.ReportMetric(float64(expansions), "expansions/route")
		})
	}
}
