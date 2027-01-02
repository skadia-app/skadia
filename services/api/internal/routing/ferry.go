package routing

import "github.com/skadia-app/skadia/services/api/internal/routing/graph"

// The price of a crossing answers one question: which detour on land is worth a
// ship? Riding and walking on a good way cost about 1 to 2 per metre, for every
// profile. Finding the pier, waiting and boarding cost a fixed amount whatever the
// distance, like a detour of three to five kilometres. So a boat over a river does
// not replace a bridge nearby. On board, a metre costs about twice as much as on a
// good way: a long crossing pays where the way around is clearly longer, but a ship
// along the shore does not replace the tour. There are no timetables and fares in
// the map data, so they cannot count.
const (
	ferryBoardingCost float32 = 5000
	ferryCostPerMetre float32 = 3
)

// wayClassFerry marks the cost factors of a ferry, for which the searches charge
// boarding and no climb.
const wayClassFerry uint8 = 1

// ferryName is the kind of way in the segments of a route.
var ferryName = graph.HighwayName(graph.HighwayFerry)

// ferryCost is the same for all profiles: on board it does not matter what they
// prefer on land.
func ferryCost(use wayUse) EdgeCostFactors {
	cost := ferryCostPerMetre
	if use&wayToDestination != 0 {
		cost += toDestinationPenalty
	}
	return EdgeCostFactors{Flat: cost, WayClass: wayClassFerry}
}

// boardingCost is the fixed part of the price of a crossing, half of it at each end
// of a ferry. Only where the ferries go on over the water and no way on land is
// open, nobody gets off and nothing is due there. A stop at a pier in between costs
// as much as boarding again: it takes time, and so does changing ships. The price
// depends on the way alone, not on the one before, so all searches charge the same.
func (ecf EdgeCostFactors) boardingCost(reader GraphReader, cfg *CostConfig, from, to uint64) float32 {
	if ecf.WayClass != wayClassFerry {
		return 0
	}
	var cost float32
	if !isOnTheWater(reader, cfg, from, to) {
		cost += ferryBoardingCost / 2
	}
	if !isOnTheWater(reader, cfg, to, from) {
		cost += ferryBoardingCost / 2
	}
	return cost
}

// isOnTheWater reports whether the ferry between node and other goes on at node
// with another one, without a way on land there that the profile may use. It sees
// the ways that lead away from node, in all tiles. Therefore the price is half of
// boarding too low at a stop that only has one-way steps down to it, and that much
// too high where the data splits a one-way ferry on the water. The routes are valid.
func isOnTheWater(reader GraphReader, cfg *CostConfig, node, other uint64) bool {
	otherLat, otherLon, _ := reader.NodeCoord(other)
	land, goesOn := false, false
	reader.ForEachEdge(node, func(ev EdgeView) {
		for _, tags1 := range [2]uint64{ev.Tags1, graph.OppositeDirection(ev.Tags1)} {
			ecf := cfg.EdgeCost(tags1, ev.Tags2)
			if ecf.isPlace() {
				land = true
			} else if !ecf.Blocked() && (ev.TargetLat != otherLat || ev.TargetLon != otherLon) {
				goesOn = true
			}
		}
	})
	return goesOn && !land
}

// climb works out what the climb on a way costs, along its profile if there is one.
// On board nobody climbs or recovers, so a ferry leaves the state as it is, however
// many parts the data splits it into.
func (ecf EdgeCostFactors) climb(before PathState, ev EdgeView, elevs []int32, segDistsCm []uint16, cfg *CostConfig) HysteresisResult {
	switch {
	case ecf.WayClass == wayClassFerry:
		return HysteresisResult{State: before}
	case len(segDistsCm) > 0:
		return propagateHysteresisProfileCm(before, elevs, segDistsCm, cfg)
	default:
		return propagateHysteresis(before, ev.DeltaEle*100, int32(ev.Dist)*10, cfg)
	}
}

// isPlace reports whether a route may begin, end or stop on the edge. Nobody can
// do that in the middle of the water.
func (ecf EdgeCostFactors) isPlace() bool {
	return !ecf.Blocked() && ecf.WayClass != wayClassFerry
}

// edgeElevProfile returns the elevations along an edge in decimeters and the
// distances between them in centimeters. On a ferry they lead evenly from one pier
// to the other: the stored distances end at 655 m, and in tiles built before
// graph.Build leveled ferries, the elevations are those of islands and bridges.
func edgeElevProfile(g *graph.Graph, edge uint32) ([]int32, []uint16) {
	// Tiles built without a terrain model have places for elevations, but none.
	if len(g.EdgeElevProf) == 0 {
		return nil, nil
	}
	start, end := g.EdgeElevOff[edge], g.EdgeElevOff[edge+1]
	elevs := g.EdgeElevProf[start:end]
	if len(elevs) <= 1 || len(g.EdgeElevSegDist) == 0 {
		return elevs, nil
	}
	if graph.IsFerry(g.EdgeTags1[edge]) {
		return betweenPiers(elevs[0], elevs[len(elevs)-1], g.EdgeDist[edge])
	}
	// Every edge before this one has one distance less than elevations.
	return elevs, g.EdgeElevSegDist[start-edge : end-edge-1]
}

func betweenPiers(from, to int32, lengthCm uint32) ([]int32, []uint16) {
	const maxPartCm = 1<<16 - 1
	parts := max(1, (lengthCm+maxPartCm-1)/maxPartCm)
	elevs, distances := make([]int32, parts+1), make([]uint16, parts)
	elevs[0] = from
	for i := range parts {
		distances[i] = uint16(uint64(lengthCm)*uint64(i+1)/uint64(parts) - uint64(lengthCm)*uint64(i)/uint64(parts))
		elevs[i+1] = from + int32(int64(to-from)*int64(i+1)/int64(parts))
	}
	return elevs, distances
}
