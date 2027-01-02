package enrichment

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/bestefforts"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/enrichment/lifts"
)

// persistStreamLiftPlan replaces stored results atomically. The caller retains
// the lift lock and recomputes activity totals only after this commit succeeds.
func persistStreamLiftPlan(
	ctx context.Context, db *database.DB, userID, activityID string, plan streamLiftPlan, run liftRun,
) (liftResult, int, error) {
	osmCandidates, stage3 := plan.osmCandidates, plan.stage3
	// 4. Atomic destructive cleanup + rebuild.
	//
	// Pre-fix the cleanup (DELETE candidates, NULL-out rejected pointers,
	// DELETE segment_efforts) and the rebuild (INSERT segment_efforts +
	// audit candidates) ran on db.Pool as auto-commit statements. If the
	// rebuild failed mid-way after the cleanup committed, the activity was
	// left in an empty/inconsistent lift state with no recovery hook — the
	// advisory lock made the next caller skip silently, so the bad state
	// could persist indefinitely.
	//
	// The fix wraps cleanup + rebuild in a single transaction: on any
	// failure both phases roll back together and the original rows
	// (including rejected_by_user audit rows with their original
	// segment_effort_id pointers) are restored. RecomputeLiftStats stays
	// outside the Tx — it has its own internal Tx for the activities.lift_*
	// UPDATE + gear-stats refresh, and a recompute failure leaves the
	// committed lift candidates / segment_efforts intact (re-running
	// enrichment recovers stale activities.lift_* values).
	//
	// All write helpers here have *Tx variants that route via tx.Exec.
	// The check for rejected rows (IsRejectedAnySourceInWindow) runs on it, too:
	// only the Tx knows if it has discarded the decisions of the user.
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return liftResult{}, 0, fmt.Errorf("enrichStreamLifts: begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // Rollback after Commit is a no-op

	known, err := knownLiftsTx(ctx, tx, userID, activityID)
	if err != nil {
		return liftResult{}, 0, err
	}
	var before []bestefforts.TimeRange
	if !run.derivedFollows {
		before, err = database.CountedLiftRangesTx(ctx, tx, activityID)
		if err != nil {
			return liftResult{}, 0, err
		}
	}
	liftsBefore, err := cleanupLiftDetectionTx(ctx, tx, userID, activityID, false, osmCandidates)
	if err != nil {
		return liftResult{}, 0, err
	}

	if run.discardDecisions {
		if err := discardLiftDecisionsTx(ctx, tx, userID, activityID); err != nil {
			return liftResult{}, 0, err
		}
		known = nil
	}

	eligibility, err := liftCandidateEligibility(ctx, tx, userID, activityID, osmCandidates)
	if err != nil {
		return liftResult{}, 0, err
	}

	osmMatches, err := persistSnappedLiftResults(ctx, tx, userID, activityID, eligibility, plan)
	if err != nil {
		return liftResult{}, 0, err
	}

	// 6. Stage 3 — for OSM lifts no Stage-1/2 ride covered (or, in pure-OSM
	//    mode, for every OSM lift), run the time-window SQL with the same
	//    shape cap used by Stage 1/2 and emit one segment_efforts row plus
	//    one review-required candidate (source='osm', confirmed=false).
	//    Uses UNNEST batch inserts to reduce roundtrips to ≤2 INSERTs for
	//    any number of plan entries.
	if len(stage3) > 0 {
		n, err := insertStage3SegmentEffortsBatched(ctx, db, tx, userID, activityID, eligibility, osmCandidates, stage3)
		if err != nil {
			return liftResult{}, 0, fmt.Errorf("enrichStreamLifts: stage 3 batch insert: %w", err)
		}
		osmMatches += n
	}

	if err := keepLiftReviewTx(ctx, tx, activityID, known); err != nil {
		return liftResult{}, 0, err
	}
	// The stages store what they need to tell rides apart. The ascent and the
	// descent of every ride, whichever stage found it, are calculated here.
	if err := database.RecomputeLiftMetersTx(ctx, tx, userID, activityID); err != nil {
		return liftResult{}, 0, fmt.Errorf("enrichStreamLifts: %w", err)
	}
	liftsAfter, err := database.ImportedLiftSegmentIDs(ctx, tx, activityID)
	if err != nil {
		return liftResult{}, 0, fmt.Errorf("enrichStreamLifts: %w", err)
	}

	var queued bool
	if !run.derivedFollows {
		queued, err = database.QueueCountedLiftRangeChangeTx(ctx, tx, userID, activityID, before, run.bulk)
		if err != nil {
			return liftResult{}, 0, err
		}
	}

	// Commit the cleanup + rebuild atomically. RecomputeLiftStats runs on
	// db.Pool (its own internal Tx) afterwards: a recompute failure here
	// leaves the candidates / segment_efforts in their correct rebuilt
	// state and only activities.lift_* are stale, recoverable by re-running
	// enrichment.
	if err := tx.Commit(ctx); err != nil {
		return liftResult{}, 0, fmt.Errorf("enrichStreamLifts: commit tx: %w", err)
	}

	segmentIDs := slices.Concat(liftsBefore, liftsAfter)
	slices.Sort(segmentIDs)
	result := liftResult{segmentIDs: slices.Compact(segmentIDs), liftRangesQueued: queued}
	return result, osmMatches, nil
}

func persistSnappedLiftResults(
	ctx context.Context, tx pgx.Tx, userID, activityID string,
	eligibility database.LiftEligibility, plan streamLiftPlan,
) (int, error) {
	rides, osmCandidates, stage2 := plan.rides, plan.osmCandidates, plan.stage2
	// 5. Persist Stage-1 + Stage-2 results inside the Tx.
	//
	// Preserve soft-rejections. Before each
	// SnapAction-Snap insert (canonical or suppressed-merge) we ask the DB
	// whether a soft-rejected audit-row (any source) already covers the
	// same window (boundary deltas ≤ 5 s). When yes, the entire insert is
	// skipped — both the segment_effort and the audit-row — so the user's
	// reject survives re-enrichment instead of being overwritten by a fresh
	// canonical row.
	//
	// This pre-check uses IsRejectedAnySourceInWindow
	// (symmetric, source-agnostic) rather than IsOSMRejectedInWindow
	// (source='osm' only). The asymmetric helper would let a heuristic-
	// rejected window pass this guard, insert a fresh segment_effort, and
	// then have insertAuditCandidateTx's downstream symmetric guard skip
	// the audit-row — leaving an orphan segment_effort that
	// recomputeLiftStats counts via the segment_efforts arm (NOT EXISTS a
	// rejected audit row pointing at it → it gets counted), bypassing the
	// user's reject. The symmetric guard at the early-exit shuts that gap.
	osmMatches := 0
	mergedEfforts := map[int]string{} // by the first ride of the merge
	for _, res := range stage2 {
		ride := rides[res.RideIdx]
		switch res.Action {
		case lifts.SnapActionSnap:
			if res.SuppressedByMerge {
				// Only a candidate, which references the ride stored for the first of
				// the merge. Without one all lifts of the merge are rejected.
				effortID, stored := mergedEfforts[res.MergedRideIndices[0]]
				if !stored {
					continue
				}
				if err := insertAuditCandidateTx(ctx, tx, userID, activityID, ride.Ride, effortID); err != nil {
					return 0, fmt.Errorf("enrichStreamLifts: insert suppressed audit candidate: %w", err)
				}
				continue
			}
			osm := osmCandidates[res.OSMCandidateIdx]
			// Pre-check the per-ride window — the audit-row writes
			// ride.Ride.StartedAt/EndedAt, so that is the window the
			// rejected-window predicate is evaluated against.
			// A merge is only gone if all its rides are rejected.
			members := []int{res.RideIdx}
			if res.IsCableHoldMerge {
				members = res.MergedRideIndices
			}
			suppressed := true
			for _, idx := range members {
				rejected, err := database.IsRejectedAnySourceInWindow(ctx, tx, activityID, rides[idx].Ride.StartedAt, rides[idx].Ride.EndedAt)
				if err != nil {
					return 0, fmt.Errorf("enrichStreamLifts: check rejected window: %w", err)
				}
				suppressed = suppressed && rejected
			}
			if suppressed {
				continue
			}
			// Canonical Stage-1 snap or canonical Stage-2 merge.
			startedAt, durationS, ascentM, distanceM := canonicalRideMetrics(rides, res, osm)
			effortID, err := insertSegmentEffortTx(ctx, tx, userID, activityID, eligibility, osm,
				startedAt, durationS, distanceM, ascentM, res.IsReverse,
				true /*isLiftSegmentMatch*/, false /*isMethodAOnly*/, res.IsCableHoldMerge)
			if err != nil {
				return 0, fmt.Errorf("enrichStreamLifts: insert segment_effort: %w", err)
			}
			mergedEfforts[res.RideIdx] = effortID
			// Only links the rejected row if this ride of a merge is rejected.
			if err := insertAuditCandidateTx(ctx, tx, userID, activityID, ride.Ride, effortID); err != nil {
				return 0, fmt.Errorf("enrichStreamLifts: insert audit candidate: %w", err)
			}
			osmMatches++

		case lifts.SnapActionPassthrough:
			if err := insertHeuristicCandidateTx(ctx, tx, userID, activityID, ride.Ride); err != nil {
				return 0, fmt.Errorf("enrichStreamLifts: insert heuristic candidate: %w", err)
			}

		case lifts.SnapActionMultiRideGroup:
			// Stage 2 should have rewritten this; if anything slips through
			// treat as heuristic-only (defensive).
			if err := insertHeuristicCandidateTx(ctx, tx, userID, activityID, ride.Ride); err != nil {
				return 0, fmt.Errorf("enrichStreamLifts: insert heuristic candidate (defensive): %w", err)
			}
		}
	}

	return osmMatches, nil
}
