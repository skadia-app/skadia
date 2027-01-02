package routing

import (
	"github.com/skadia-app/skadia/services/api/internal/routing/graph"
)

const costBlocked float32 = 10_000 // effectively impassable

// tvSeverity maps trail_visibility enum (0..6) to additive penalty multipliers.
// 0=unknown, 1=excellent, 2=good → 0.
// 3=intermediate→1, 4=bad→2, 5=horrible→3, 6=no→4.
var tvSeverity = [7]float32{0, 0, 0, 1, 2, 3, 4}

// Type aliases for graph package landmark types (avoids import cycle).
type LandmarkSetID = graph.LandmarkSetID

const (
	LandmarkSetA    = graph.LandmarkSetA
	LandmarkSetB    = graph.LandmarkSetB
	LandmarkSetC    = graph.LandmarkSetC
	LandmarkSetD    = graph.LandmarkSetD
	NumLandmarkSets = graph.NumLandmarkSets
	LandmarksPerSet = graph.LandmarksPerSet
)

// EdgeCostFactors are pure costfactor multipliers (NOT pre-multiplied by distance).
// The A*-Loop computes: distM * interpolated_costfactor.
// Blocked() tells whether a profile may use the edge at all.
type EdgeCostFactors struct {
	Flat     float32 // costfactor for flat terrain
	Up       float32 // uphillcostfactor (0 = use Flat)
	Down     float32 // downhillcostfactor (0 = use Flat)
	WayClass uint8   // wayClassFerry, or 0 for every way on land
	grade    trailGrade
}

// travelCost prices the edge in its direction of travel. For incoming
// views, reverse the height difference before calling this method.
func (ev EdgeView) travelCost(price func(uint64, uint64) EdgeCostFactors) EdgeCostFactors {
	return price(ev.Tags1, ev.Tags2).onGrade(ev.DeltaEle, float32(ev.Dist)/100)
}

// blockedEdge is the answer for an edge the profile must not use. It is returned
// before any calculation, so that no bonus or factor can make the edge usable.
var blockedEdge = EdgeCostFactors{Flat: costBlocked}

// Blocked reports whether the profile must not use the edge. Every search asks
// this way, so that all of them see the same network.
func (ecf EdgeCostFactors) Blocked() bool { return ecf.Flat >= costBlocked }

// slopeWeighted blends the terrain factors without changing the caller's
// elevation, distance, or way-transition costs. Zero slope factors use Flat.
func (ecf EdgeCostFactors) slopeWeighted(upWeight, downWeight float32) float32 {
	up := ecf.Up
	down := ecf.Down
	if up == 0 {
		up = ecf.Flat
	}
	if down == 0 {
		down = ecf.Flat
	}
	flatWeight := float32(1.0) - upWeight - downWeight
	if flatWeight < 0 {
		flatWeight = 0
	}
	return up*upWeight + ecf.Flat*flatWeight + down*downWeight
}

// CostMin returns the minimum of Flat, Up, Down — the most optimistic
// cost factor for backward search. Zero Up/Down are treated as Flat.
// Defined on routing.EdgeCostFactors (returned by cfg.EdgeCost()),
// NOT on graph.EdgeCostFactors (used in UnifiedCSR).
func (ecf EdgeCostFactors) CostMin() float32 {
	up := ecf.Up
	if up == 0 {
		up = ecf.Flat
	}
	down := ecf.Down
	if down == 0 {
		down = ecf.Flat
	}
	return min(ecf.Flat, up, down)
}

// CostConfig holds the routing cost configuration.
// EdgeCost is a closure created from the sport profile.
type CostConfig struct {
	changedUse func(tags1, tags2 uint64) bool
	// Elevation Hysteresis
	UphillCost        float32
	DownhillCost      float32
	UphillCutoff      float32
	DownhillCutoff    float32
	ElevPenaltyBuffer float32 // meters
	ElevMaxBuffer     float32 // meters
	ElevBufferReduce  float32 // buffer decay rate: mm drain per mm distance (BRouter elevationbufferreduce * 0.01)

	// Turn cost (cost per turn, applied in A* loop)
	TurnCost float32

	// A* control
	Pass0Coefficient float32

	// Precomputed from above
	MaxLatentCost float32

	// AvgCostPerKm is the calibrated average BadRouter cost per km of air distance.
	// Used to convert time-based isochrone budgets to cost budgets.
	AvgCostPerKm float32

	// SnapThresholdM controls when approach segments are emitted. If the snap
	// distance exceeds this value (in meters), a straight-line approach segment
	// is added. Zero means default (100m).
	SnapThresholdM float32

	// Edge cost function — receives packed tag words directly, no Graph pointer needed.
	// Supports graph readers that expose packed tags without a Graph pointer.
	EdgeCost func(tags1, tags2 uint64) EdgeCostFactors

	// WayPenalties maps OSM way ID to a cost multiplier (must be >= 1.0).
	// Nil means no penalties active (fast path in lookupWayPenalty).
	WayPenalties map[int64]float32

	// EdgeCostRaw is the unpenalized edge cost closure. Used for metrics
	// accumulation during retrack so that QualitySum reflects true path
	// quality, not penalty-distorted cost.
	// When WayPenalties is nil, EdgeCost and EdgeCostRaw are the same closure.
	EdgeCostRaw func(tags1, tags2 uint64) EdgeCostFactors
}

// RouteRequest defines start/destination for a routing query.
type RouteRequest struct {
	FromLat float64
	FromLon float64
	ToLat   float64
	ToLon   float64
}

// DefaultTrekkingConfig returns a CostConfig for trekking/hiking.
// Deprecated: Use DefaultCostConfig() or BuildCostConfig() instead.
func DefaultTrekkingConfig() *CostConfig {
	return DefaultCostConfig()
}
