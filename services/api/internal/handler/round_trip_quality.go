package handler

import (
	"context"
	"errors"
	"fmt"

	"github.com/skadia-app/skadia/services/api/internal/routing"
)

// LoopQuality classifies a round-trip suggestion by how "loop-like" it is.
type LoopQuality string

const (
	LoopQualityLoop        LoopQuality = "loop"
	LoopQualityPartialLoop LoopQuality = "partial_loop"
	LoopQualityOutAndBack  LoopQuality = "out_and_back"
)

// RoundTripOptions configures the quality-gate thresholds.
type RoundTripOptions struct {
	MaxAvgFlatDifference  float32
	MaxAvgFlatVsBaseline  float32
	MaxLeg2DistanceFactor float32
	OverlapCheckThreshold float64
	SoftPenaltyFactor     float32
}

// DefaultRoundTripOptions returns the tested defaults.
func DefaultRoundTripOptions() RoundTripOptions {
	return RoundTripOptions{
		MaxAvgFlatDifference:  0.5,
		MaxAvgFlatVsBaseline:  1.5,
		MaxLeg2DistanceFactor: 1.8,
		OverlapCheckThreshold: 0.60,
		SoftPenaltyFactor:     1.3,
	}
}

// RoundTripResult is the outcome of one variant's round-trip construction.
type RoundTripResult struct {
	Leg1        *routing.RouteResult
	Leg2        *routing.RouteResult
	LoopQuality LoopQuality
	OverlapPct  float64
	AvgFlatLeg1 float32
	AvgFlatLeg2 float32
}

// passesQualityGate returns true iff leg2 is not significantly worse than leg1.
func passesQualityGate(
	leg1, leg2 *routing.RouteResult,
	baselineAvgFlat float32,
	opts RoundTripOptions,
) bool {
	qualityOK := false
	diff := leg2.AvgFlat() - leg1.AvgFlat()
	if diff <= opts.MaxAvgFlatDifference {
		qualityOK = true
	} else if leg2.AvgFlat() <= opts.MaxAvgFlatVsBaseline*baselineAvgFlat {
		qualityOK = true
	}
	if !qualityOK {
		return false
	}

	if leg1.DistanceM == 0 {
		return true
	}
	if leg2.DistanceM > float64(opts.MaxLeg2DistanceFactor)*leg1.DistanceM {
		return false
	}

	return true
}

// routeBack routes from the turning point of a loop to its start. Quality and
// overlap compare whole ways, so a way back over parts of neighbouring ways
// cannot be judged. A loop may still end on the way on which it began.
func routeBack(ctx context.Context, router *routing.UnifiedRouter, turn, start routing.LatLon,
	cfg *routing.CostConfig,
) (*routing.RouteResult, error) {
	route, err := router.RouteVia(ctx, []routing.LatLon{turn, start}, cfg)
	if err != nil {
		return nil, err
	}
	if len(route.EdgeHandles) == 0 && !route.WithinOneWay {
		return nil, errors.New("way back without a whole way")
	}
	return route, nil
}

// suggestRoundTripVariant constructs a round-trip from a Pareto-selected variant
// node back to the source. It:
//  1. Reconstructs leg1 from the Pareto slab (source → variant node).
//  2. Routes leg2 naturally (variant node → source).
//  3. Checks WayID overlap and quality gate.
//  4. If overlap is high, retries leg2 with soft penalties on leg1's way IDs.
//  5. Classifies the result as loop / partial_loop / out_and_back.
func suggestRoundTripVariant(
	ctx context.Context,
	router *routing.UnifiedRouter,
	rs *routing.ReachableState,
	srcLat, srcLon float64,
	node *routing.ReachableNode,
	stateIdx int,
	cfg *routing.CostConfig,
	opts RoundTripOptions,
	baselineAvgFlat float32,
) (*RoundTripResult, error) {
	if opts.SoftPenaltyFactor < 1.0 {
		return nil, fmt.Errorf("SoftPenaltyFactor must be >= 1.0, got %f", opts.SoftPenaltyFactor)
	}
	if stateIdx < 0 || stateIdx >= len(node.StateSlabIDs) {
		return nil, fmt.Errorf("stateIdx %d out of range [0, %d)", stateIdx, len(node.StateSlabIDs))
	}

	// --- Leg 1: reconstruct from Pareto state ---
	paretoNode := node
	stateSlabID := paretoNode.StateSlabIDs[stateIdx]
	leg1, leg1Edges, err := routing.ReconstructAndBuildRoute(rs, stateSlabID, router.Reader())
	if err != nil {
		return nil, fmt.Errorf("leg1 reconstruction: %w", err)
	}
	leg1WayIDs := routing.ExtractWayIDsFromEdges(leg1Edges, router.Reader())

	// --- Leg 2: natural route back ---
	turn, start := routing.LatLon{Lat: paretoNode.Lat, Lon: paretoNode.Lon}, routing.LatLon{Lat: srcLat, Lon: srcLon}
	leg2Natural, err := routeBack(ctx, router, turn, start, cfg)
	if err != nil {
		return nil, fmt.Errorf("leg2 natural: %w", err)
	}

	// Use EdgeHandles (populated by retrackUnified) to extract WayIDs via reader.EdgeOSMID().
	// Segments[].OsmWayID is always 0 for RouteVia results (makeSegmentFromTags has no
	// GraphReader access), so ExtractWayIDsFromRouteResult would always return an empty set.
	leg2NaturalWayIDs := routing.ExtractWayIDsFromHandles(leg2Natural.EdgeHandles, router.Reader())
	overlap := routing.ComputeWayIDOverlap(leg1WayIDs, leg2NaturalWayIDs)
	naturalQualityOK := passesQualityGate(leg1, leg2Natural, baselineAvgFlat, opts)

	// --- Decision tree ---
	var leg2Final *routing.RouteResult
	var quality LoopQuality

	switch {
	case overlap < opts.OverlapCheckThreshold && naturalQualityOK:
		leg2Final = leg2Natural
		quality = LoopQualityLoop

	case overlap < opts.OverlapCheckThreshold && !naturalQualityOK:
		leg2Final = leg2Natural
		quality = LoopQualityPartialLoop // was: LoopQualityOutAndBack — low overlap means legs differ, so it IS a loop, just poor quality

	default:
		// High overlap — try penalty rerun
		penaltyCfg := *cfg
		penaltyCfg.WayPenalties = make(map[int64]float32, len(leg1WayIDs))
		for wid := range leg1WayIDs {
			penaltyCfg.WayPenalties[wid] = opts.SoftPenaltyFactor
		}

		leg2Penalized, penErr := routeBack(ctx, router, turn, start, &penaltyCfg)

		if penErr != nil || leg2Penalized == nil {
			leg2Final = leg2Natural
			if naturalQualityOK {
				quality = LoopQualityPartialLoop
			} else {
				quality = LoopQualityOutAndBack
			}
		} else if passesQualityGate(leg1, leg2Penalized, baselineAvgFlat, opts) {
			leg2Final = leg2Penalized
			newOverlap := routing.ComputeWayIDOverlap(leg1WayIDs,
				routing.ExtractWayIDsFromHandles(leg2Penalized.EdgeHandles, router.Reader()))
			if newOverlap < opts.OverlapCheckThreshold {
				quality = LoopQualityLoop
			} else {
				quality = LoopQualityPartialLoop
			}
		} else {
			leg2Final = leg2Natural
			if naturalQualityOK {
				quality = LoopQualityPartialLoop
			} else {
				quality = LoopQualityOutAndBack
			}
		}
	}

	routing.PenaltyRerunCount.WithLabelValues(string(quality)).Inc()

	return &RoundTripResult{
		Leg1:        leg1,
		Leg2:        leg2Final,
		LoopQuality: quality,
		OverlapPct:  overlap,
		AvgFlatLeg1: leg1.AvgFlat(),
		AvgFlatLeg2: leg2Final.AvgFlat(),
	}, nil
}
