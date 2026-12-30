package enrichment

import (
	"context"
	"fmt"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/enrichment/lifts"
)

// streamLiftPlan keeps the ordered detector output and the candidate indices
// together until persistence. Preparation does not modify stored lift results.
type streamLiftPlan struct {
	rides         []lifts.RideWithIndices
	osmCandidates []lifts.OSMLiftCandidate
	stage2        []lifts.SnapResult
	stage3        []lifts.Stage3PlanEntry
}

func prepareStreamLiftPlan(
	ctx context.Context, db *database.DB, userID, activityID string,
	stream []EnrichmentStreamPoint, sportType string, opts lifts.LiftDetectionOpts, hasOSM bool,
) (streamLiftPlan, error) {
	// 1. Heuristic detection (in-process) — index-bearing variant so Stage 2
	//    can correlate ride boundaries against the underlying samples for
	//    cable-hold signal evaluation.
	//    When heuristic is disabled, rides stays nil; Stage 1 and Stage 2 are
	//    nil-safe (they range over the slice) and produce no output.
	var streamPts []lifts.StreamPoint
	var rides []lifts.RideWithIndices
	if opts.Heuristic {
		streamPts = make([]lifts.StreamPoint, 0, len(stream))
		for _, sp := range stream {
			streamPts = append(streamPts, lifts.StreamPoint{
				Time:      sp.Time,
				Lat:       sp.Lat,
				Lng:       sp.Lng,
				AltitudeM: sp.AltitudeM,
				SpeedMs:   sp.SpeedMs,
				DistanceM: sp.DistanceM,
			})
		}
		rides = lifts.DetectHeuristicWithIndices(streamPts, lifts.DefaultDetectorConfig(sportType))
	}

	// 2. Pre-fetch OSM-lift candidates in the activity neighbourhood with
	//    their resolved segment_id + segment_version_id, length and bearing.
	//    When osm_lifts is empty (no OSM data globally) the pipeline
	//    short-circuits to "all rides are heuristic-only".
	//
	//    Both reads run BEFORE the destructive cleanup Tx below — they are
	//    pure reads of pre-existing data (osm_lifts + activity_tracks +
	//    segments) that the Tx neither modifies nor depends on. Running them
	//    on db.Pool keeps the Tx window short.
	//
	//    When OSM-snap is disabled we skip both OSM candidate loading and all
	//    snap stages — rides stay as heuristic-only candidates.
	var err error
	var osmCandidates []lifts.OSMLiftCandidate
	var overlaps []lifts.RideOSMOverlap
	if hasOSM && opts.OSMSnap {
		osmCandidates, err = loadOSMLiftCandidates(ctx, db, activityID, userID)
		if err != nil {
			return streamLiftPlan{}, fmt.Errorf("enrichStreamLifts: load osm candidates: %w", err)
		}
		overlaps, err = computeRideOSMOverlaps(ctx, db, streamPts, rides, osmCandidates)
		if err != nil {
			return streamLiftPlan{}, fmt.Errorf("enrichStreamLifts: compute overlaps: %w", err)
		}
	}

	stage2, stage3 := planStreamLiftMatches(opts, rides, osmCandidates, overlaps, streamPts)
	return streamLiftPlan{rides: rides, osmCandidates: osmCandidates, stage2: stage2, stage3: stage3}, nil
}

func planStreamLiftMatches(
	opts lifts.LiftDetectionOpts, rides []lifts.RideWithIndices,
	osmCandidates []lifts.OSMLiftCandidate, overlaps []lifts.RideOSMOverlap, streamPts []lifts.StreamPoint,
) ([]lifts.SnapResult, []lifts.Stage3PlanEntry) {
	// 3. Pipeline. Mode dispatch based on resolved opts:
	//    - pure-OSM (heuristic=false, OSMSnap=true): MethodACoverageGapForAllOSM
	//      emits one Stage3PlanEntry per OSM candidate; snap stages are nil-safe
	//      no-ops with rides=nil.
	//    - heuristic-only (heuristic=true, OSMSnap=false): stages 1/2/3 are
	//      skipped; all rides become heuristic-only candidates.
	//    - both-on: full pipeline (Stage 1 → 2 → Stage 3 coverage gap).
	//    Pure in-memory; no DB access.
	var stage2 []lifts.SnapResult
	var stage3 []lifts.Stage3PlanEntry
	if opts.OSMSnap {
		if opts.Heuristic {
			// Full pipeline: snap rides against OSM, then Stage 3 fills remaining.
			stage1 := lifts.SnapToOSMLifts(rides, osmCandidates, overlaps, streamPts, nil)
			stage2 = lifts.MergeMultiRideForOSM(stage1, rides, osmCandidates, overlaps, streamPts)
			stage3 = lifts.MethodACoverageGap(stage2, osmCandidates)
		} else {
			// Pure-OSM: no heuristic rides, probe every OSM candidate via Stage 3.
			stage3 = lifts.MethodACoverageGapForAllOSM(osmCandidates)
		}
	} else {
		// Heuristic-only (both-off already returned above).
		// Run Stage 1 with no OSM candidates so every ride gets SnapActionPassthrough,
		// then Stage 2 (also a no-op with no multi-ride groups). This reuses the
		// existing write loop (which handles SnapActionPassthrough by calling
		// insertHeuristicCandidateTx) without duplicating code.
		stage1 := lifts.SnapToOSMLifts(rides, nil, nil, streamPts, nil)
		stage2 = lifts.MergeMultiRideForOSM(stage1, rides, nil, nil, streamPts)
		// stage3 remains nil — no Stage-3 candidates in heuristic-only mode.
	}

	return stage2, stage3
}
