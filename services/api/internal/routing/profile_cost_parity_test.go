package routing

import (
	"encoding/binary"
	"fmt"
	"hash/fnv"
	"math"
	"testing"

	"github.com/skadia-app/skadia/services/api/internal/routing/graph"
)

// The digests record exact float32 results, including direction factors, for
// synthetic packed tags. Deliberate cost-rule/default changes must update them.
func TestProfileCostExactResults(t *testing.T) {
	expected := map[string]string{
		"gravel":           "b3ba6f2ad4084154",
		"gravel/custom":    "2f0c0fa3e5716b9e",
		"gravel/limited":   "a88e89f29faceef1",
		"hiking":           "d012175b3d79081d",
		"hiking/custom":    "68fe40dfd7a08974",
		"hiking/limited":   "df6c793d417cbeb9",
		"landmark":         "e8e278b2e5e5060f",
		"mtb":              "baf9ffb62338c90c",
		"mtb/custom":       "3dc4298a04863708",
		"mtb/limited":      "96206fcc02b486bf",
		"nil":              "9d2200872d7dcce8",
		"road":             "1ff158226c4c54e7",
		"road/custom":      "fdde6fa6a1594891",
		"road/limited":     "5bd7165823423f4e",
		"trekking":         "bfb3bd6ef89ae532",
		"trekking/custom":  "54679e4a4de0652a",
		"trekking/limited": "e3bbb0dac1dd1431",
	}
	tags := profileCostParityTags()
	for name, cfg := range profileCostParityConfigs(t) {
		t.Run(name, func(t *testing.T) {
			cfg.AllowFerries = new(false) // the landmarks include them, TestFerryCost has the price
			cost := buildEdgeCostClosure(cfg)
			if name == "landmark" {
				cost = BuildLandmarkEdgeCostClosure()
			}
			digest := fnv.New64a()
			var data [13]byte
			for _, tag := range tags {
				got := cost(tag[0], tag[1])
				binary.LittleEndian.PutUint32(data[0:4], math.Float32bits(got.Flat))
				binary.LittleEndian.PutUint32(data[4:8], math.Float32bits(got.Up))
				binary.LittleEndian.PutUint32(data[8:12], math.Float32bits(got.Down))
				data[12] = got.WayClass
				_, _ = digest.Write(data[:])
			}
			got := fmt.Sprintf("%016x", digest.Sum64())
			if got != expected[name] {
				t.Errorf("%s: %d edge results digest = %s, want %s", name, len(tags), got, expected[name])
			}
		})
	}
}

func profileCostParityConfigs(t testing.TB) map[string]ProfileConfig {
	t.Helper()
	configs := map[string]ProfileConfig{"nil": {}, "landmark": landmarkClosureProfile()}
	for _, name := range ValidProfileNames {
		base, err := BuiltinProfile(name)
		if err != nil {
			t.Fatal(err)
		}
		configs[name] = base
		custom := MergeProfile(base, ProfileConfig{
			PathCost: new(float32(.7)), TrackCost: new(float32(2.3)), TrackGrade1Cost: new(float32(.8)), TrackGrade2Cost: new(float32(1.7)),
			TrackGrade3Cost: new(float32(2.1)), TrackGrade4Cost: new(float32(3.2)), TrackGrade5Cost: new(float32(4.3)),
			FootwayCost: new(float32(1.1)), CyclewayCost: new(float32(.9)), BridlewayCost: new(float32(1.2)), PedestrianCost: new(float32(2.7)),
			ResidentialCost: new(float32(1.4)), ServiceCost: new(float32(1.9)), UnclassifiedCost: new(float32(2.4)),
			TertiaryCost: new(float32(3.1)), SecondaryCost: new(float32(4.3)), PrimaryCost: new(float32(5.7)),
			MaxSacScale: new(6), SacPreferred: new(2), MaxMtbScale: new(5), MaxViaFerrata: new(6), AllowUnscaledViaFerrata: new(true),
			AllowSteps: new(true), WetWeather: new(true), MaxTrailVisibility: new(6), TrailVisibilityPenalty: new(float32(.37)),
			ForestBonus: new(float32(.23)), NoisePenalty: new(float32(.67)), TrafficPenalty: new(float32(.41)), ProtectedBonus: new(float32(.83)),
			CyclerouteBoost: new(float32(.31)), HikerouteBoost: new(float32(.59)),
		})
		configs[name+"/custom"] = custom
		configs[name+"/limited"] = MergeProfile(custom, ProfileConfig{MaxSacScale: new(3), MaxMtbScale: new(2), MaxViaFerrata: new(2), AllowUnscaledViaFerrata: new(false), MaxTrailVisibility: new(3), AllowSteps: new(false)})
	}
	return configs
}

func profileCostParityTags() [][2]uint64 {
	var tags [][2]uint64
	// Highway/surface/grade defaults and overrides, including packed fallbacks.
	for hw := range uint64(32) {
		for sf := range uint64(64) {
			for grade := range uint64(8) {
				tags = append(tags, [2]uint64{hw | sf<<5 | grade<<11, 0})
			}
		}
	}
	// Direction/access/difficulty gates combined with wet surfaces, both boosts
	// and independently non-zero enrichment values. Visibility stays in its enum.
	state := uint64(1)
	next := func(n uint64) uint64 {
		state = state*6364136223846793005 + 1442695040888963407
		return (state >> 32) % n
	}
	for range 16384 {
		t1 := 5 + next(18) | next(38)<<5 | next(8)<<11 | next(8)<<14 | next(8)<<17 | next(8)<<24 | next(8)<<27 | next(8)<<30 | next(2)<<36 | next(2)<<37 | next(2)<<61
		t2 := next(101) | next(101)<<7 | next(7)<<14 | next(4)<<17 | next(2)<<19 | next(2)<<20 | next(7)<<33 | next(7)<<36
		tags = append(tags, [2]uint64{t1, t2})
	}
	return tags
}

func TestProfileCostCapturesConfigValues(t *testing.T) {
	cfg := profileCostParityConfigs(t)["hiking/custom"]
	cost := buildEdgeCostClosure(cfg)
	tags := profileCostParityTags()
	before := make([]EdgeCostFactors, len(tags))
	for i, tag := range tags {
		before[i] = cost(tag[0], tag[1])
	}
	*cfg.PathCost = 49
	*cfg.MaxSacScale = 0
	*cfg.SacPreferred = 6
	*cfg.ForestBonus = 0
	*cfg.CyclerouteBoost = 1
	*cfg.WetWeather = false
	for i, tag := range tags {
		if got := cost(tag[0], tag[1]); got != before[i] {
			t.Fatalf("edge %d changed after config mutation: %+v != %+v", i, got, before[i])
		}
	}
}

func TestProfileCostDoesNotAllocate(t *testing.T) {
	for name, cfg := range profileCostParityConfigs(t) {
		cost := buildEdgeCostClosure(cfg)
		t1 := graph.EncodeOSMTags(&graph.RawTags{Highway: "track", Surface: "dirt", SacScale: "hiking", Tracktype: "grade3"})
		t2 := graph.EncodeEnrichmentTags(&graph.RawEnrichment{ForestPct: 47, NoiseScore: 23, TrafficClass: 2, ProtectedArea: 1, IsCycleroute: true, IsHikeroute: true})
		if got := testing.AllocsPerRun(100, func() { profileCostBenchmarkSink = cost(t1, t2) }); got != 0 {
			t.Errorf("%s: allocations=%g, want 0", name, got)
		}
	}
}

var profileCostBenchmarkSink EdgeCostFactors

func BenchmarkProfileCost(b *testing.B) {
	edges := [][2]uint64{
		{uint64(graph.HighwayPath) | 12<<5 | 1<<14, 43 | 23<<7 | 2<<14 | 1<<17 | 1<<19 | 1<<20 | 4<<36},
		{uint64(graph.HighwayTrack) | 8<<5 | 3<<11, 0},
		{uint64(graph.HighwayResidential) | 1<<5, 91 | 12<<7 | 4<<14},
		{uint64(graph.HighwayTertiary) | 10<<5 | 1<<36 | 1<<61, 0},
		{uint64(graph.HighwaySteps) | 22<<5 | 3<<14, 3 << 36},
		{uint64(graph.HighwayCycleway) | 1<<5, 1 << 19},
		{uint64(graph.HighwayViaFerrata) | 22<<5, 2 << 33},
		{uint64(graph.HighwayFootway) | 14<<5 | 5<<24, 1 << 20},
	}
	for name, cfg := range profileCostParityConfigs(b) {
		b.Run(name, func(b *testing.B) {
			cost := buildEdgeCostClosure(cfg)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				edge := edges[i%len(edges)]
				profileCostBenchmarkSink = cost(edge[0], edge[1])
			}
		})
	}
}
