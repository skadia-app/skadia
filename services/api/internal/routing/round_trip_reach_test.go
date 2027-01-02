package routing

import "testing"

// The path bends back towards the start. Only distance along the path
// counts for the turnaround. The costly spur is queued before the limit
// is known but must not appear in the final set.
func TestRoundTripReachUsesTheFirstArrival(t *testing.T) {
	g := makeTestGraph([][3]float64{{1, 1, 0}, {1, 1.001, 0}, {1.001, 1.001, 0}, {1.001, 1, 0}, {1.002, 1, 0}, {1, 1.005, 0}}, [][4]int{
		{0, 1, 10000, 16}, {0, 5, 25000, 11}, {1, 2, 10000, 16}, {2, 3, 10000, 16}, {3, 4, 10000, 16},
	})
	r := newTestRouter(g)
	for _, tc := range []struct {
		price, average  float32
		want, fixedWant int
	}{
		{1, 1000, 4, 4}, {50, 1000, 4, 1}, {1, 1500, 5, 4},
	} {
		cfg := simpleCostConfig()
		cfg.AvgCostPerKm = tc.average
		cfg.EdgeCost = func(tags, _ uint64) EdgeCostFactors {
			if tags == tinyTags1Residential {
				return EdgeCostFactors{Flat: 2 * tc.price}
			}
			return EdgeCostFactors{Flat: tc.price}
		}
		nodes, rs, truncated, err := r.FindRoundTripNodes(t.Context(), 1, 1, cfg, 400)
		if err != nil || truncated || len(nodes) != tc.want {
			t.Errorf("price %v, average %v: got %d nodes, truncated %t, error %v; want %d", tc.price, tc.average, len(nodes), truncated, err, tc.want)
		}
		for _, n := range nodes {
			if n.NodeID == 5 || len(n.States) == 0 || len(n.StateSlabIDs) != len(n.States) {
				t.Fatalf("invalid node %+v", n)
			}
			for i, state := range n.States {
				if state.DistanceM != rs.slab.states[n.StateSlabIDs[i]].dist {
					t.Fatal("state and reconstruction differ")
				}
			}
		}
		fixed, _, _, err := r.FindReachableWithCoords(t.Context(), 1, 1, cfg, 300)
		if err != nil || len(fixed) != tc.fixedWant {
			t.Errorf("fixed budget: got %d nodes, err %v", len(fixed), err)
		}
	}
}

func TestRoundTripReachAcrossGap(t *testing.T) {
	// A 1 km round trip has a 250–750 m turnaround band. The original
	// estimate pays for 900 m at unit cost.
	for _, tc := range []struct {
		gapCM int
		price float32
		want  int
	}{
		{75_000, 50, 2},  // The upper boundary can raise the budget.
		{75_001, 50, 1},  // One centimetre too far.
		{500_000, 50, 1}, // No junction for five kilometres.
		{80_000, 1, 2},   // Affordable, but must not fund another 400 m.
	} {
		g := makeTestGraph([][3]float64{{1, 1, 0}, {1.045, 1, 0}, {1.049, 1, 0}},
			[][4]int{{0, 1, tc.gapCM, 16}, {1, 2, 40_000, 16}})
		cfg := simpleCostConfig()
		cfg.AvgCostPerKm = 1200
		cfg.EdgeCost = func(uint64, uint64) EdgeCostFactors { return EdgeCostFactors{Flat: tc.price} }
		nodes, _, truncated, err := newTestRouter(g).FindRoundTripNodes(t.Context(), 1, 1, cfg, 1000)
		if err != nil || truncated || len(nodes) != tc.want {
			t.Errorf("gap %d cm, price %v: got %d nodes, truncated %t, error %v; want %d", tc.gapCM, tc.price, len(nodes), truncated, err, tc.want)
		}
	}
}

func TestRoundTripReachRetainsExpansionLimit(t *testing.T) {
	reader := makeReachableTestGraph(t)
	src, _, ok := reader.NearestNode(47.05, 8.05)
	if !ok {
		t.Fatal("no start node")
	}
	rs, err := findReachable(t.Context(), reader, src, simpleCostConfig(), reachBudget{limit: 1, targetM: 300}, 1)
	if err != nil || !rs.truncated || rs.truncatedReason != "max_expansions" {
		t.Fatalf("expected a partial search at the step limit, got %v, %v", rs.truncatedReason, err)
	}
}

func TestRoundTripReachExhaustedBeforeTarget(t *testing.T) {
	rs, err := findReachable(t.Context(), &tinyTestReader{}, 0, simpleCostConfig(), reachBudget{limit: 1, targetM: 10000}, maxExpansions)
	if err != nil || rs.truncated || len(rs.fronts) != len(tinyNodes) {
		t.Fatalf("expected complete search of a small graph, got %d nodes, truncated %t, error %v", len(rs.fronts), rs.truncated, err)
	}
}

func TestRoundTripReachStateLimitBeforeTarget(t *testing.T) {
	rs := newReachableState()
	// Leave room for just one state, without expanding a large graph.
	rs.slab.states = rs.slab.states[:maxStates-1]
	rs.tryInsert(1, paretoState{cost: 50, dist: 50})
	rs.tryInsert(2, paretoState{cost: 100, dist: 100})
	rs.finishReachable(reachBudget{limit: 1, targetM: 1000})
	if !rs.truncated || rs.truncatedReason != "max_states" || rs.fronts[1] == nil || rs.fronts[2] != nil {
		t.Fatalf("expected a partial search at the state limit, got %q, fronts %v", rs.truncatedReason, rs.fronts)
	}
}
