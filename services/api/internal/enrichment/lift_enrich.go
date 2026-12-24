// Lift enrichment (heuristic, OSM snap, OSM-only matches, deduplication and
// candidate storage). Evaluation of behaviour changes is described in the
// lifts package documentation.

package enrichment

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/editor"
	"github.com/skadia-app/skadia/services/api/internal/enrichment/lifts"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// enrichStreamLifts is the lift-detection adapter (OSM-snap — three-stage
// snap pipeline). It is registered as a stream-enrichment module in
// stream_enrich.go and replaces the legacy independent Method A + Method B
// pair from services/ml/enrichment/lifts.py.
//
// Pipeline (must run in this order — see snap.go header):
//  1. DetectHeuristic     — rides from the in-memory stream
//  2. SnapToOSMLifts      — Stage 1, conservative snap
//  3. MergeMultiRideForOSM — Stage 2, cable-hold recovery
//  4. MethodACoverageGap  — Stage 3, OSM-only safety net
//  5. RecomputeLiftStats  — recount activities.lift_* with the dedup query
func enrichStreamLifts(
	ctx context.Context,
	db *database.DB,
	userID, activityID string,
	stream []EnrichmentStreamPoint,
) error {
	_, err := enrichStreamLiftsOpts(ctx, db, userID, activityID, stream, liftRun{})
	return err
}

// liftRun holds what a caller of the lift detection decides per run.
type liftRun struct {
	// skipGearRefresh forwards to RecomputeLiftStats; bulk paths refresh the
	// gear once at their end.
	skipGearRefresh bool
	// forceDisableOSMSnap turns off the snapping to lifts from map data.
	forceDisableOSMSnap bool
	// replace says that the stored lifts can belong to an earlier recording:
	// the run removes them also if the sport has no lifts, and it waits for
	// another run instead of relying on its result.
	replace bool
	// segments receives the lifts from map data whose efforts were replaced.
	// Without it the detection refreshes their stored results itself.
	segments *database.SegmentCollector
}

// liftResult says what a run changed. It is valid next to an error, too.
type liftResult struct {
	// detected is true after a completed detection, not after a skip or a
	// cleanup. Only a completed detection can establish that the activity
	// really has zero lifts.
	detected bool
	// cleared is true if stored lifts were removed without a detection.
	cleared bool
	// segmentIDs are the lifts from map data whose efforts were replaced.
	segmentIDs []string
}

// liftLockWait is how long a run that has to replace the lifts waits for another.
const liftLockWait = time.Minute

// enrichStreamLiftsOpts loads the user enrichment settings, then calls
// detectStreamLifts with those settings so the core can resolve the final
// LiftDetectionOpts after it fetches the Activity (for activity-level override
// pointers).
func enrichStreamLiftsOpts(
	ctx context.Context,
	db *database.DB,
	userID, activityID string,
	stream []EnrichmentStreamPoint,
	run liftRun,
) (liftResult, error) {
	settings, err := db.GetEnrichmentSettings(ctx, userID)
	if err != nil {
		return liftResult{}, fmt.Errorf("enrichStreamLiftsOpts: get enrichment settings: %w", err)
	}
	return detectStreamLifts(ctx, db, userID, activityID, stream, run, settings)
}

// detectStreamLifts replaces the lifts of an activity with those of its stream.
// It takes loaded settings, so that runs over many activities load them once,
// and applies the overrides of the activity after reading it.
//
// Mode dispatch (from the resolved options):
//   - Both false → clean up derived rows while preserving rejected audit rows.
//   - Heuristic=false, OSMSnap=true → pure-OSM: MethodACoverageGapForAllOSM
//     emits one Stage3PlanEntry per OSM candidate; inserted via
//     insertStage3SegmentEffortsBatched.
//   - Heuristic=true, OSMSnap=false → heuristic-only: rides stay as
//     heuristic candidates, no snap stages.
//   - Both true → the full pipeline.
func detectStreamLifts(
	ctx context.Context, db *database.DB, userID, activityID string, stream []EnrichmentStreamPoint,
	run liftRun, settings *model.EnrichmentSettings,
) (liftResult, error) {
	result, err := replaceStreamLifts(ctx, db, userID, activityID, stream, run, settings)
	// After the lift lock is free: refreshing whole segments takes longer than
	// the detection. The lifts themselves are stored, so a failure is no
	// failure of the detection.
	if err := db.SegmentEffortsChanged(ctx, run.segments, result.segmentIDs...); err != nil {
		slog.Warn("enrichStreamLifts: refresh of the segments failed", "activity_id", activityID, "error", err)
	}
	return result, err
}

func replaceStreamLifts(
	ctx context.Context, db *database.DB, userID, activityID string, stream []EnrichmentStreamPoint,
	run liftRun, settings *model.EnrichmentSettings,
) (liftResult, error) {
	// Serialize concurrent re-enrichments of the same activity.
	//
	// Without this lock, two callers (e.g. cron retry + manual retry, or two
	// stream-enrichment pipeline runs) can race on the DELETE → INSERT
	// sequence below. That race produces duplicated rows on the audit-row
	// path (lookupCanonicalSegmentEffortIDTx's `ORDER BY created_at DESC LIMIT
	// 1` becomes non-deterministic) and orphaned segment_efforts.
	//
	// The lock is session-scoped on a dedicated connection that is held
	// until the function returns (database.TryLiftLock). A lock that ends
	// with its transaction is unsuitable here: this function does not run
	// inside a single transaction (RecomputeLiftStats and the gear-refresh
	// helper open their own internal transactions and would deadlock or
	// require signature changes in helpers outside this file's scope).
	//
	// One attempt and an early return are preferred over waiting for the
	// lock: another worker is already producing the same result, so
	// doubling up wastes CPU without changing the outcome. That does not hold
	// if the stored lifts have to be replaced: the other worker can have read
	// the earlier recording.
	var wait time.Duration
	if run.replace {
		wait = liftLockWait
	}
	lock, err := db.TryLiftLock(ctx, activityID, wait)
	if err != nil {
		return liftResult{}, fmt.Errorf("enrichStreamLifts: %w", err)
	}
	if lock == nil && run.replace {
		return liftResult{}, errors.New("enrichStreamLifts: another run still holds the lifts of the activity")
	}
	if lock == nil {
		slog.Info("enrichStreamLifts: another worker is enriching this activity, skipping",
			"activity_id", activityID)
		return liftResult{}, nil
	}
	defer lock.Unlock()

	act, err := db.GetActivity(ctx, activityID)
	if err != nil {
		return liftResult{}, fmt.Errorf("enrichStreamLifts: get activity: %w", err)
	}
	if act == nil {
		return liftResult{}, nil
	}
	subType := ""
	if act.SubType != nil {
		subType = *act.SubType
	}
	if !lifts.IsLiftRelevant(act.SportType, subType, act.IsIndoor, act.IsElectric, act.IsVirtual) {
		if !run.replace {
			return liftResult{}, nil
		}
		return clearStreamLifts(ctx, db, userID, activityID)
	}

	// Resolve the effective detection opts for this activity, incorporating
	// the per-activity override pointers that were loaded with the Activity
	// above. The master toggle and user-level sub-settings come from settings;
	// the override pointers are nullable (nil = inherit user setting).
	opts := lifts.EffectiveLiftDetectionOpts(
		settings.EnableLiftDetection,
		settings.EnableLiftDetectionOSM,
		settings.EnableLiftDetectionHeuristic,
		act.LiftDetectionOSMOverride,
		act.LiftDetectionHeuristicOverride,
	)
	if run.forceDisableOSMSnap {
		opts.OSMSnap = false
	}

	// Both-off: delete existing non-rejected candidates so stale rows from a
	// previous enabled run do not persist after the user disables detection.
	// Soft-rejected rows (rejected_by_user=true) are preserved — they are
	// user-authored audit traces and must not be erased by a settings change.
	// The corresponding segment_efforts for previously-inserted OSM snaps are
	// also removed; a future re-enable will re-derive them from the stream.
	// Cleanup must run before returning, so stale candidates cannot reappear
	// when detection is enabled again.
	if !opts.Heuristic && !opts.OSMSnap {
		slog.Debug("enrichStreamLifts: both heuristic and OSM-snap disabled, cleaning up stale candidates",
			"activity_id", activityID)
		return clearStreamLifts(ctx, db, userID, activityID)
	}

	// empty-OSM fallback: when osm_lifts is empty the snap stages cannot run, but
	// the heuristic detector still does — its rides land as unsegmented
	// heuristic candidates (the user-confirm flow takes over from there).
	var hasOSM bool
	if err := db.Pool.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM osm_lifts LIMIT 1)").Scan(&hasOSM); err != nil {
		return liftResult{}, fmt.Errorf("enrichStreamLifts: check osm_lifts: %w", err)
	}
	if !hasOSM {
		slog.Info("enrichStreamLifts: osm_lifts is empty — running heuristic detector without snap pipeline",
			"activity_id", activityID)
	}

	// Verify track exists (user_id guard prevents cross-user reads).
	var trackExists bool
	if err := db.Pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM activity_tracks at
			JOIN activities a ON a.id = at.activity_id
			WHERE at.activity_id = $1 AND a.user_id = $2
		)`, activityID, userID).Scan(&trackExists); err != nil {
		return liftResult{}, fmt.Errorf("enrichStreamLifts: check track: %w", err)
	}
	if !trackExists {
		return liftResult{}, nil
	}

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
		rides = lifts.DetectHeuristicWithIndices(streamPts, lifts.DefaultDetectorConfig(act.SportType))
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
	var osmCandidates []lifts.OSMLiftCandidate
	var overlaps []lifts.RideOSMOverlap
	if hasOSM && opts.OSMSnap {
		osmCandidates, err = loadOSMLiftCandidates(ctx, db, activityID, userID)
		if err != nil {
			return liftResult{}, fmt.Errorf("enrichStreamLifts: load osm candidates: %w", err)
		}
		overlaps, err = computeRideOSMOverlaps(ctx, db, streamPts, rides, osmCandidates)
		if err != nil {
			return liftResult{}, fmt.Errorf("enrichStreamLifts: compute overlaps: %w", err)
		}
	}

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
	// Read helpers that touch only pre-existing rejected rows
	// (IsRejectedAnySourceInWindow) keep using db.Pool: those rows are
	// preserved by the Tx's `NOT alc.rejected_by_user` DELETE filter, so a
	// separate-connection read returns correct results regardless of
	// READ COMMITTED visibility.
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return liftResult{}, fmt.Errorf("enrichStreamLifts: begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // Rollback after Commit is a no-op

	known, err := knownLiftsTx(ctx, tx, userID, activityID)
	if err != nil {
		return liftResult{}, err
	}
	liftsBefore, err := cleanupLiftDetectionTx(ctx, tx, userID, activityID, false, osmCandidates)
	if err != nil {
		return liftResult{}, err
	}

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
	for _, res := range stage2 {
		ride := rides[res.RideIdx]
		switch res.Action {
		case lifts.SnapActionSnap:
			osm := osmCandidates[res.OSMCandidateIdx]
			// Pre-check the per-ride window — the audit-row writes
			// ride.Ride.StartedAt/EndedAt, so that is the window the
			// rejected-window predicate is evaluated against.
			suppressed, err := db.IsRejectedAnySourceInWindow(ctx, activityID, ride.Ride.StartedAt, ride.Ride.EndedAt)
			if err != nil {
				return liftResult{}, fmt.Errorf("enrichStreamLifts: check rejected window: %w", err)
			}
			if suppressed {
				continue
			}
			if res.SuppressedByMerge {
				// Audit-only candidate referencing the canonical merge's
				// segment_effort_id. The canonical row creates the
				// segment_effort itself; we look it up by the merged
				// (activity, started_at) key. The lookup runs inside the
				// Tx so the just-inserted canonical row is visible.
				canonicalEffortID, err := lookupCanonicalSegmentEffortIDTx(ctx, tx, activityID, rides[res.MergedRideIndices[0]].Ride.StartedAt)
				if err != nil {
					return liftResult{}, fmt.Errorf("enrichStreamLifts: lookup canonical merge id: %w", err)
				}
				if err := insertAuditCandidateTx(ctx, db, tx, userID, activityID, ride.Ride, canonicalEffortID); err != nil {
					return liftResult{}, fmt.Errorf("enrichStreamLifts: insert suppressed audit candidate: %w", err)
				}
				continue
			}
			// Canonical Stage-1 snap or canonical Stage-2 merge.
			startedAt, durationS, ascentM, distanceM := canonicalRideMetrics(rides, res, osm)
			effortID, err := insertSegmentEffortTx(ctx, tx, userID, activityID, osm,
				startedAt, durationS, distanceM, ascentM, res.IsReverse,
				true /*isLiftSegmentMatch*/, false /*isMethodAOnly*/, res.IsCableHoldMerge)
			if err != nil {
				return liftResult{}, fmt.Errorf("enrichStreamLifts: insert segment_effort: %w", err)
			}
			if err := insertAuditCandidateTx(ctx, db, tx, userID, activityID, ride.Ride, effortID); err != nil {
				return liftResult{}, fmt.Errorf("enrichStreamLifts: insert audit candidate: %w", err)
			}
			osmMatches++

		case lifts.SnapActionPassthrough:
			if err := insertHeuristicCandidateTx(ctx, tx, userID, activityID, ride.Ride); err != nil {
				return liftResult{}, fmt.Errorf("enrichStreamLifts: insert heuristic candidate: %w", err)
			}

		case lifts.SnapActionMultiRideGroup:
			// Stage 2 should have rewritten this; if anything slips through
			// treat as heuristic-only (defensive).
			if err := insertHeuristicCandidateTx(ctx, tx, userID, activityID, ride.Ride); err != nil {
				return liftResult{}, fmt.Errorf("enrichStreamLifts: insert heuristic candidate (defensive): %w", err)
			}
		}
	}

	// 6. Stage 3 — for OSM lifts no Stage-1/2 ride covered (or, in pure-OSM
	//    mode, for every OSM lift), run the time-window SQL with the same
	//    shape cap used by Stage 1/2 and emit one segment_efforts row plus
	//    one review-required candidate (source='osm', confirmed=false).
	//    Uses UNNEST batch inserts to reduce roundtrips to ≤2 INSERTs for
	//    any number of plan entries.
	if len(stage3) > 0 {
		n, err := insertStage3SegmentEffortsBatched(ctx, db, tx, userID, activityID, osmCandidates, stage3)
		if err != nil {
			return liftResult{}, fmt.Errorf("enrichStreamLifts: stage 3 batch insert: %w", err)
		}
		osmMatches += n
	}

	if err := keepLiftReviewTx(ctx, tx, activityID, known); err != nil {
		return liftResult{}, err
	}
	liftsAfter, err := database.ImportedLiftSegmentIDs(ctx, tx, activityID)
	if err != nil {
		return liftResult{}, fmt.Errorf("enrichStreamLifts: %w", err)
	}

	// Commit the cleanup + rebuild atomically. RecomputeLiftStats runs on
	// db.Pool (its own internal Tx) afterwards: a recompute failure here
	// leaves the candidates / segment_efforts in their correct rebuilt
	// state and only activities.lift_* are stale, recoverable by re-running
	// enrichment.
	if err := tx.Commit(ctx); err != nil {
		return liftResult{}, fmt.Errorf("enrichStreamLifts: commit tx: %w", err)
	}

	segmentIDs := slices.Concat(liftsBefore, liftsAfter)
	slices.Sort(segmentIDs)
	result := liftResult{segmentIDs: slices.Compact(segmentIDs)}
	var recomputeOpts []database.RecomputeOpt
	if run.skipGearRefresh {
		recomputeOpts = append(recomputeOpts, database.WithSkipGearRefresh())
	}
	if err := db.RecomputeLiftStats(ctx, userID, activityID, recomputeOpts...); err != nil {
		return result, fmt.Errorf("enrichStreamLifts: recompute lift stats: %w", err)
	}

	slog.Debug("enrichStreamLifts: done",
		"activity_id", activityID,
		"osm_matches", osmMatches,
		"heuristic_rides", len(rides),
	)
	result.detected = opts.Heuristic || (opts.OSMSnap && hasOSM)
	return result, nil
}

// clearStreamLifts removes the detected lifts of an activity for which the
// detection does not run. The caller holds the lift lock.
func clearStreamLifts(ctx context.Context, db *database.DB, userID, activityID string) (liftResult, error) {
	var stored bool
	if err := db.Pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM activities WHERE id = $1 AND user_id = $2 AND lift_count > 0
		) OR EXISTS (
			SELECT 1 FROM activity_lift_candidates WHERE activity_id = $1 AND NOT rejected_by_user
		) OR EXISTS (
			SELECT 1 FROM segment_efforts se JOIN segments s ON s.id = se.segment_id
			WHERE se.activity_id = $1 AND `+database.ImportedLiftSQL("s")+`
		)`, activityID, userID).Scan(&stored); err != nil {
		return liftResult{}, fmt.Errorf("enrichStreamLifts: check stored lifts: %w", err)
	}
	if !stored {
		return liftResult{}, nil
	}
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return liftResult{}, fmt.Errorf("enrichStreamLifts: both-off begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	segmentIDs, err := cleanupLiftDetectionTx(ctx, tx, userID, activityID, true, nil)
	if err != nil {
		return liftResult{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return liftResult{}, fmt.Errorf("enrichStreamLifts: both-off commit: %w", err)
	}
	result := liftResult{cleared: true, segmentIDs: segmentIDs}
	// This happens rarely, so the gear follows right away, also in bulk runs.
	if err := db.RecomputeLiftStats(ctx, userID, activityID); err != nil {
		return result, fmt.Errorf("enrichStreamLifts: both-off recompute lift stats: %w", err)
	}
	return result, nil
}

// ClearLifts removes the detected lifts of an activity in which none are
// detected, for example because its recording has no GPS, and checks its totals
// again if there were any. Rejected lifts stay as decisions of the user.
func ClearLifts(ctx context.Context, db *database.DB, userID, activityID string, settings StreamEnrichmentSettings) error {
	run := settings.liftRun()
	run.replace = true
	result, err := detectStreamLifts(ctx, db, userID, activityID, nil, run, &model.EnrichmentSettings{})
	if !result.cleared {
		return err
	}
	// The lifts are gone, also if a later step failed.
	if settings.PublishRuleSources {
		if markErr := db.SetRuleSourcesUnavailable(ctx, userID, activityID, true, "totals"); markErr != nil {
			return errors.Join(err, markErr)
		}
	}
	if recheckErr := recheckTotalsAfterLifts(ctx, db, userID, activityID, settings); recheckErr != nil {
		return errors.Join(err, recheckErr)
	}
	if settings.PublishRuleSources {
		err = errors.Join(err, db.SetRuleSourcesUnavailable(ctx, userID, activityID, false, "totals"))
	}
	return err
}

// knownLift is the time range of a stored lift and whether the user confirmed it.
type knownLift struct {
	StartedAt, EndedAt time.Time
	Confirmed          bool
}

// knownLiftsTx locks the activity first, so that no lift is confirmed or rejected
// until the detection has stored its result.
func knownLiftsTx(ctx context.Context, tx pgx.Tx, userID, activityID string) ([]knownLift, error) {
	if _, err := tx.Exec(ctx, `SELECT 1 FROM activities WHERE id = $1 AND user_id = $2 FOR NO KEY UPDATE`, activityID, userID); err != nil {
		return nil, fmt.Errorf("lock activity of the lifts: %w", err)
	}
	rows, err := tx.Query(ctx, `
		SELECT started_at, ended_at, confirmed FROM activity_lift_candidates
		WHERE activity_id = $1 AND NOT rejected_by_user`, activityID)
	if err != nil {
		return nil, fmt.Errorf("load known lifts: %w", err)
	}
	known, err := pgx.CollectRows(rows, pgx.RowToStructByPos[knownLift])
	if err != nil {
		return nil, fmt.Errorf("load known lifts: %w", err)
	}
	return known, nil
}

// keepLiftReviewTx confirms the detected lifts that the user had confirmed. If
// others were not known before, the activity asks for a review again.
func keepLiftReviewTx(ctx context.Context, tx pgx.Tx, activityID string, known []knownLift) error {
	starts, ends, confirmed := make([]time.Time, len(known)), make([]time.Time, len(known)), make([]bool, len(known))
	for i, k := range known {
		starts[i], ends[i], confirmed[i] = k.StartedAt, k.EndedAt, k.Confirmed
	}
	isKnown := `EXISTS (
		SELECT 1 FROM unnest($2::timestamptz[], $3::timestamptz[], $4::boolean[]) AS k(started_at, ended_at, confirmed)
		WHERE ` + database.SameLiftSQL("c", "k.started_at", "k.ended_at")
	if _, err := tx.Exec(ctx, `
		UPDATE activity_lift_candidates c SET confirmed = true
		WHERE c.activity_id = $1 AND NOT c.rejected_by_user AND `+isKnown+` AND k.confirmed)`,
		activityID, starts, ends, confirmed); err != nil {
		return fmt.Errorf("keep confirmed lifts: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE activities a SET lifts_acknowledged_at = NULL
		WHERE a.id = $1 AND a.lifts_acknowledged_at IS NOT NULL AND EXISTS (
			SELECT 1 FROM activity_lift_candidates c
			WHERE c.activity_id = a.id AND NOT c.rejected_by_user AND NOT c.confirmed
			  AND NOT `+isKnown+` AND k.confirmed IS NOT NULL))`,
		activityID, starts, ends, confirmed); err != nil {
		return fmt.Errorf("ask for a review of new lifts: %w", err)
	}
	return nil
}

// cleanupLiftDetectionTx removes derived lift rows while preserving rejected
// audit decisions and returns the lifts from map data that lost efforts. The
// caller owns the transaction and activity advisory lock, and stores efforts on
// no other lifts than the candidates.
func cleanupLiftDetectionTx(ctx context.Context, tx pgx.Tx, userID, activityID string, bothOff bool, candidates []lifts.OSMLiftCandidate) ([]string, error) {
	prefix := "enrichStreamLifts: "
	rejectedLabel := "rejected audit"
	if bothOff {
		prefix += "both-off "
		rejectedLabel = "rejected"
	}
	stored := make([]string, len(candidates))
	for i, c := range candidates {
		stored[i] = c.SegmentID
	}
	segmentIDs, err := database.LockImportedLiftEffortsTx(ctx, tx, activityID, userID, stored...)
	if err != nil {
		return nil, fmt.Errorf("%s%w", prefix, err)
	}
	// Idempotent delete — guard user_id so only the activity's owner is
	// affected. Rows with rejected_by_user=true are intentionally preserved:
	// they are user-authored audit traces that must survive re-enrichment
	// (soft-reject). The re-insert path uses insertHeuristicCandidateTx (and
	// insertAuditCandidateTx) to suppress re-detection of overlapping
	// rejected candidates.
	if _, err := tx.Exec(ctx, `
		DELETE FROM activity_lift_candidates alc
		USING activities a
		WHERE alc.activity_id = $1 AND a.id = alc.activity_id AND a.user_id = $2
		  AND NOT alc.rejected_by_user
	`, activityID, userID); err != nil {
		return nil, fmt.Errorf("%sdelete candidates: %w", prefix, err)
	}
	// Break the orphan FK on soft-rejected audit rows. Those
	// rows are intentionally preserved across re-enrichment so the user's
	// reject decision survives, but their segment_effort_id pointer would
	// dangle once the segment_efforts DELETE below removes the referenced
	// row. There is no DB-level FK from activity_lift_candidates →
	// segment_efforts (the hypertable's composite PK is not referenceable),
	// so an explicit NULL update is the only way to keep the audit row
	// orphan-free. The column is nullable since migration 000357. NULL is
	// the correct soft-reject state (matches the heuristic-rejected case
	// where the candidate never had a segment_effort).
	//
	// With cleanup and rebuild atomic in one transaction, the
	// NULL-update is no longer a defensive measure against rebuild failure
	// (Tx-rollback would restore both the segment_efforts rows and the
	// original pointers). It IS still required on the success path: the
	// segment_efforts DELETE that follows would otherwise leave the
	// preserved rejected rows pointing at deleted IDs after Commit. Keeping
	// the NULL-update preserves that contract regardless of Tx outcome.
	if _, err := tx.Exec(ctx, `
		UPDATE activity_lift_candidates alc
		SET segment_effort_id = NULL
		FROM activities a
		WHERE alc.activity_id = $1
		  AND a.id = alc.activity_id
		  AND a.user_id = $2
		  AND alc.rejected_by_user = true
		  AND alc.segment_effort_id IS NOT NULL
	`, activityID, userID); err != nil {
		return nil, fmt.Errorf("%snull-out %s segment_effort_id: %w", prefix, rejectedLabel, err)
	}
	if _, err := tx.Exec(ctx, `
		DELETE FROM segment_efforts se
		USING activities a, segments s
		WHERE se.activity_id = $1
		  AND a.id = se.activity_id
		  AND a.user_id = $2
		  AND s.id = se.segment_id
		  AND `+database.ImportedLiftSQL("s")+`
	`, activityID, userID); err != nil {
		return nil, fmt.Errorf("%sdelete lift segment_efforts: %w", prefix, err)
	}

	return segmentIDs, nil
}

// loadOSMLiftCandidates fetches every OSM lift in PostGIS proximity of the
// activity track, resolves the latest segment_version per lift (by version
// number, without withdrawn ones), and returns a slice in candidate order.
// Lifts without a corresponding `segments` row (no segment_versions match) are
// dropped — they cannot be snapped onto.
func loadOSMLiftCandidates(ctx context.Context, db *database.DB, activityID, userID string) ([]lifts.OSMLiftCandidate, error) {
	query := `
		SELECT DISTINCT ON (l.osm_id)
			l.osm_id,
			COALESCE(l.name, '') AS name,
			ST_Length(l.geom::geography) AS length_m,
			degrees(ST_Azimuth(ST_StartPoint(l.geom), ST_EndPoint(l.geom))) AS bearing_deg,
			s.id AS segment_id,
			sv.id AS segment_version_id
		FROM osm_lifts l
		JOIN segments s ON s.osm_lift_id = l.osm_id AND ` + database.ImportedLiftSQL("s") + `
		JOIN LATERAL (
			SELECT id FROM segment_versions sv
			WHERE sv.segment_id = s.id
			  AND sv.validity_basis <> 'rollback_retired'
			ORDER BY sv.version_number DESC
			LIMIT 1
		) sv ON true,
		(
			SELECT at.track_full AS geom
			FROM activity_tracks at
			JOIN activities a ON a.id = at.activity_id
			WHERE at.activity_id = $1 AND a.user_id = $2
		) route
		WHERE ST_DWithin(route.geom::geography, l.geom::geography, $3)
		ORDER BY l.osm_id, (l.name IS NULL), (l.aerialway IS NULL), ST_Length(l.geom) DESC, COALESCE(l.source_region, '')
	`
	rows, err := db.Pool.Query(ctx, query, activityID, userID, float64(lifts.ProximityM))
	if err != nil {
		return nil, fmt.Errorf("query: %w", err)
	}
	defer rows.Close()
	out := []lifts.OSMLiftCandidate{}
	for rows.Next() {
		var c lifts.OSMLiftCandidate
		if err := rows.Scan(&c.OSMID, &c.Name, &c.LengthM, &c.BearingDeg, &c.SegmentID, &c.SegmentVersionID); err != nil {
			return nil, fmt.Errorf("scan: %w", err)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// computeRideOSMOverlaps issues one PostGIS query per ride that returns
// the maximum ride-line deviation and intersection-length against every
// OSM candidate. Each ride is shipped as a WKT LineString built from the
// in-memory stream points between StartSampleIdx and EndSampleIdx. When the
// ride has fewer than 2 GPS-bearing samples the overlap query is skipped
// (the ride cannot be matched against any OSM geometry without a track).
func computeRideOSMOverlaps(
	ctx context.Context,
	db *database.DB,
	stream []lifts.StreamPoint,
	rides []lifts.RideWithIndices,
	candidates []lifts.OSMLiftCandidate,
) ([]lifts.RideOSMOverlap, error) {
	if len(rides) == 0 || len(candidates) == 0 {
		return nil, nil
	}
	osmIDs := make([]int64, len(candidates))
	for i, c := range candidates {
		osmIDs[i] = c.OSMID
	}
	osmIdxByID := make(map[int64]int, len(candidates))
	for i, c := range candidates {
		osmIdxByID[c.OSMID] = i
	}
	var out []lifts.RideOSMOverlap
	for ri, ride := range rides {
		wkt := rideLineStringWKT(stream, ride)
		if wkt == "" {
			continue
		}
		const query = `
			WITH route AS (
				SELECT ST_GeomFromText($1, 4326) AS geom
			),
			route_points AS (
				SELECT (dp).geom AS geom
				FROM route,
				LATERAL ST_DumpPoints(ST_Segmentize(route.geom::geography, 10)::geometry) AS dp
			),
			dedup_lifts AS (
				SELECT DISTINCT ON (osm_id) osm_id, geom
				FROM osm_lifts
				WHERE osm_id = ANY($2)
				ORDER BY osm_id, (name IS NULL), (aerialway IS NULL), ST_Length(geom) DESC, COALESCE(source_region, '')
			)
			SELECT
				l.osm_id,
				COALESCE((
					SELECT MAX(ST_Distance(rp.geom::geography, l.geom::geography))
					FROM route_points rp
				), 0) AS route_deviation_m,
				ST_Length(
					ST_Intersection(
						ST_Buffer(route.geom::geography, $3)::geometry,
						l.geom
					)::geography
				) AS intersection_len_m
			FROM dedup_lifts l, route
		`
		rows, err := db.Pool.Query(ctx, query, wkt, osmIDs, osmSnapShapeMaxM)
		if err != nil {
			return nil, fmt.Errorf("ride %d overlap query: %w", ri, err)
		}
		for rows.Next() {
			var osmID int64
			var deviationM, isectLen *float64
			if err := rows.Scan(&osmID, &deviationM, &isectLen); err != nil {
				rows.Close()
				return nil, fmt.Errorf("scan overlap: %w", err)
			}
			if deviationM == nil || isectLen == nil {
				continue
			}
			osmIdx, ok := osmIdxByID[osmID]
			if !ok {
				continue
			}
			out = append(out, lifts.RideOSMOverlap{
				RideIdx:         ri,
				OSMIdx:          osmIdx,
				HausdorffM:      *deviationM,
				IntersectionLen: *isectLen,
			})
		}
		rowsErr := rows.Err()
		rows.Close()
		if rowsErr != nil {
			return nil, fmt.Errorf("rows err: %w", rowsErr)
		}
	}
	return out, nil
}

// rideLineStringWKT builds a 2D LineString WKT from the stream samples
// covered by the ride. Returns "" when fewer than 2 samples have GPS data.
func rideLineStringWKT(stream []lifts.StreamPoint, ride lifts.RideWithIndices) string {
	if ride.StartSampleIdx < 0 || ride.EndSampleIdx >= len(stream) {
		return ""
	}
	parts := make([]string, 0, ride.EndSampleIdx-ride.StartSampleIdx+1)
	for k := ride.StartSampleIdx; k <= ride.EndSampleIdx; k++ {
		s := stream[k]
		if s.Lat == nil || s.Lng == nil {
			continue
		}
		parts = append(parts, fmt.Sprintf("%.7f %.7f", *s.Lng, *s.Lat))
	}
	if len(parts) < 2 {
		return ""
	}
	return "LINESTRING(" + strings.Join(parts, ",") + ")"
}

// canonicalRideMetrics derives started_at + duration_s + ascent_m for a
// canonical Stage-1 snap or Stage-2 merge. For Stage 2 the canonical row
// spans from the earliest ride's StartedAt to the latest ride's EndedAt
// (which encloses the cable-hold pause); ascent sums per-ride. distance_m
// always comes from the OSM lift length (OSM is ground-truth for distance,
// the heuristic ride may have boundary drift).
func canonicalRideMetrics(rides []lifts.RideWithIndices, res lifts.SnapResult, osm lifts.OSMLiftCandidate) (time.Time, int, float64, float64) {
	if !res.IsCableHoldMerge || len(res.MergedRideIndices) <= 1 {
		r := rides[res.RideIdx].Ride
		return r.StartedAt, r.DurationS, ascentForDirection(r, res.IsReverse), osm.LengthM
	}
	first := rides[res.MergedRideIndices[0]].Ride
	last := rides[res.MergedRideIndices[len(res.MergedRideIndices)-1]].Ride
	durationS := int(last.EndedAt.Sub(first.StartedAt).Seconds())
	ascent := 0.0
	for _, idx := range res.MergedRideIndices {
		ascent += ascentForDirection(rides[idx].Ride, res.IsReverse)
	}
	return first.StartedAt, durationS, ascent, osm.LengthM
}

func ascentForDirection(r lifts.LiftRide, isReverse bool) float64 {
	if isReverse {
		return 0
	}
	return r.AscentM
}

// insertSegmentEffortTx writes one Stage-1 / Stage-2 / Stage-3 segment_efforts
// row with the OSM-snap audit flags. Returns the inserted id (UUID); the
// composite-PK hypertable design means we generate the id client-side and
// thread it back to the audit-candidate insert.
//
// Tx-bound: the INSERT must be visible to subsequent statements in the same
// Tx (lookupCanonicalSegmentEffortIDTx + ON CONFLICT semantics for
// insertAuditCandidateTx) and must roll back together with the rest of the
// rebuild on any failure.
func insertSegmentEffortTx(
	ctx context.Context,
	tx pgx.Tx,
	userID, activityID string,
	osm lifts.OSMLiftCandidate,
	startedAt time.Time,
	durationS int,
	distanceM, ascentM float64,
	isReverse, isLiftSegmentMatch, isMethodAOnly, isCableHoldMerge bool,
) (string, error) {
	effortID := uuid.NewString()
	_, err := tx.Exec(ctx, `
		INSERT INTO segment_efforts
			(id, activity_id, segment_id, segment_version_id, user_id,
			 started_at, elapsed_time_s, distance_m, elevation_gain_m,
			 is_reverse, sport_type, sub_type, in_leaderboard,
			 is_lift_segment_match, is_method_a_only, is_cable_hold_merge,
			 activity_trait_bucket_key, eligibility_policy_key, eligibility_policy_version, eligibility_source_hash)
		SELECT $1, $2, $3, $4, a.user_id, $5, $6, $7, $8, $9,
			   a.sport_type, COALESCE(NULLIF(a.sub_type, ''), 'generic'), false,
			   $10, $11, $12,
			   eligibility.activity_trait_bucket_key, eligibility.policy_key, eligibility.policy_version, eligibility.source_hash
		FROM activities a
		LEFT JOIN LATERAL (
			SELECT cep.activity_trait_bucket_key, cep.policy_key, cep.policy_version, cep.source_hash
			FROM activity_trait_projection atp
			JOIN target_course_eligibility_projection cep
			  ON cep.activity_trait_bucket_key = atp.activity_trait_bucket_key
			WHERE cep.target_kind = 'segment'
			  AND cep.target_id = $3
			  AND cep.target_version_id = $4
			  AND cep.match_allowed
			  AND atp.sport_type = CASE
				WHEN lower(trim(COALESCE(a.sport_type, ''))) IN ('', 'unknown') THEN 'generic'
				ELSE lower(trim(a.sport_type))
			  END
			  AND atp.sub_type = CASE
				WHEN lower(trim(COALESCE(a.sub_type, ''))) IN ('', 'generic') THEN '_'
				ELSE lower(trim(a.sub_type))
			  END
			  AND atp.is_indoor = COALESCE(a.is_indoor, false)
			  AND atp.is_virtual = COALESCE(a.is_virtual, false)
			  AND atp.is_electric = COALESCE(a.is_electric, false)
			ORDER BY cep.policy_version DESC
			LIMIT 1
		) eligibility ON true
		WHERE a.id = $2 AND a.user_id = $13
		ON CONFLICT DO NOTHING
	`, effortID, activityID, osm.SegmentID, osm.SegmentVersionID,
		startedAt, durationS, distanceM, ascentM, isReverse,
		isLiftSegmentMatch, isMethodAOnly, isCableHoldMerge, userID)
	if err != nil {
		return "", fmt.Errorf("insert: %w", err)
	}
	return effortID, nil
}

// insertAuditCandidateTx writes the activity_lift_candidates row that
// mirrors a Stage-1/2/3 segment_effort. The candidate carries source='osm',
// confirmed=false and segment_effort_id pointing at the effort. It must be
// explicitly reviewed before recomputeLiftStats counts the coupled effort.
//
// Symmetric soft-reject pre-check (paired with InsertHeuristicCandidateIfNotRejected
// and the comment block above it in lift_detection_db.go): before writing the
// audit-row we query for ANY soft-rejected row (regardless of source) within
// ±5 s of the new boundaries. If one exists we return nil silently — the
// rejected row stays as-is, no audit-row is upserted, and the user's reject
// persists across re-enrichment AND across OSM data imports.
//
// Why the pre-check lives here and not just at the SnapAction-entry guard
// in enrichStreamLifts: the entry guard is now also symmetric (N5b fix),
// but the upsert-site guard remains as a second line of defense. The
// failure mode it guards against is: a rejected heuristic row falls
// through both an asymmetric pre-check upstream (legacy callers, future
// callers) and the ON CONFLICT (activity_id, started_at) DO UPDATE flips
// the rejected heuristic row's source to 'osm' while keeping
// rejected_by_user=true — a once-rejected window silently poisons all
// future detection through the OSM path. Putting the symmetric guard at the
// upsert site makes the bug unreachable regardless of which caller path
// arrives here.
//
// Tx contract: the INSERT runs on tx so it commits atomically with the
// rest of the rebuild. The IsRejectedAnySourceInWindow read intentionally
// runs on db.Pool: rejected_by_user rows are preserved across the Tx's
// destructive cleanup (the DELETE filters NOT alc.rejected_by_user) and
// are not modified inside the Tx, so a separate-connection
// READ COMMITTED snapshot returns the same rows the Tx would see.
func insertAuditCandidateTx(
	ctx context.Context,
	db *database.DB,
	tx pgx.Tx,
	userID, activityID string,
	ride lifts.LiftRide,
	segmentEffortID string,
) error {
	suppressed, err := db.IsRejectedAnySourceInWindow(ctx, activityID, ride.StartedAt, ride.EndedAt)
	if err != nil {
		return fmt.Errorf("check rejected window: %w", err)
	}
	if suppressed {
		return nil
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO activity_lift_candidates
			(activity_id, started_at, ended_at, duration_s, ascent_m, descent_m, distance_m,
			 confidence, confirmed, source, segment_effort_id)
		SELECT $1, $2, $3, $4, $5, $6, $7, $8, false, 'osm', $9
		WHERE EXISTS (SELECT 1 FROM activities a WHERE a.id = $1 AND a.user_id = $10)
		ON CONFLICT (activity_id, started_at) DO UPDATE
		SET source = EXCLUDED.source,
		    segment_effort_id = EXCLUDED.segment_effort_id,
		    confirmed = EXCLUDED.confirmed
	`, activityID, ride.StartedAt, ride.EndedAt, ride.DurationS,
		ride.AscentM, ride.DescentM, ride.DistanceM, ride.Confidence,
		segmentEffortID, userID)
	if err != nil {
		return fmt.Errorf("insert: %w", err)
	}
	return nil
}

// insertHeuristicCandidateTx writes a heuristic-only candidate
// (source='heuristic', segment_effort_id=NULL, confirmed=false) for a ride
// that did not snap to any OSM lift. The SQL must run inside the
// destructive-cleanup Tx so that the INSERT (and the in-Tx-only DELETEs
// that just preceded it) commit atomically; that requires routing through
// tx.Exec rather than db.Pool.Exec.
//
// The SQL is intentionally a verbatim mirror of
// database.InsertHeuristicCandidateIfNotRejected — same NOT EXISTS reject
// filter, same ±5 s boundary tolerance, same multi-tenant user_id guard,
// same ON CONFLICT (activity_id, started_at) DO NOTHING. When the
// canonical helper changes (boundary tolerance, reject-filter shape) this
// duplicate must be updated to match. The duplication is the cost of
// keeping the destructive cleanup atomic without a Tx variant of the
// canonical helper in the database package. If a transaction-aware variant
// of InsertHeuristicCandidateIfNotRejected becomes available, use it here.
//
// Symmetric reject-filter (paired with insertAuditCandidateTx and the
// comment block above database.InsertHeuristicCandidateIfNotRejected): the
// NOT EXISTS sub-query checks rejected_by_user = true WITHOUT a source
// filter, so a rejected row of either source ('osm' or 'heuristic')
// blocks a fresh heuristic re-insert in the same window.
func insertHeuristicCandidateTx(
	ctx context.Context,
	tx pgx.Tx,
	userID, activityID string,
	ride lifts.LiftRide,
) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO activity_lift_candidates
			(activity_id, started_at, ended_at, duration_s, ascent_m, descent_m, distance_m,
			 confidence, confirmed, source)
		SELECT $1, $2, $3, $4, $5, $6, $7, $8, false, 'heuristic'
		WHERE EXISTS (SELECT 1 FROM activities a WHERE a.id = $1 AND a.user_id = $9)
		  AND NOT EXISTS (
			SELECT 1 FROM activity_lift_candidates rej
			WHERE rej.activity_id = $1
			  AND rej.rejected_by_user = true
			  AND `+database.SameLiftSQL("rej", "$2::timestamptz", "$3::timestamptz")+`
		  )
		ON CONFLICT (activity_id, started_at) DO NOTHING
	`, activityID, ride.StartedAt, ride.EndedAt, ride.DurationS,
		ride.AscentM, ride.DescentM, ride.DistanceM, ride.Confidence, userID)
	if err != nil {
		return fmt.Errorf("insert: %w", err)
	}
	return nil
}

// lookupCanonicalSegmentEffortIDTx returns the id of the segment_effort
// that the canonical Stage-2 ride just inserted (matched by activity_id +
// started_at). Runs on the caller-supplied Tx so the just-inserted
// canonical row is visible (the destructive cleanup + rebuild commits
// atomically; a separate-connection lookup would not see the row yet).
// Returns the empty string when not found — caller treats that as "no
// canonical row" and skips the audit insert.
func lookupCanonicalSegmentEffortIDTx(ctx context.Context, tx pgx.Tx, activityID string, startedAt time.Time) (string, error) {
	var id string
	err := tx.QueryRow(ctx, `
		SELECT id FROM segment_efforts
		WHERE activity_id = $1 AND started_at = $2 AND is_cable_hold_merge = true
		ORDER BY created_at DESC LIMIT 1
	`, activityID, startedAt).Scan(&id)
	if err != nil {
		return "", fmt.Errorf("lookup: %w", err)
	}
	return id, nil
}

// stage3Row holds the derived metrics for one Stage-3 plan entry after the
// per-lift time-window read, ready for the batched INSERT path.
type stage3Row struct {
	effortID  string
	osm       lifts.OSMLiftCandidate
	startedAt time.Time
	endedAt   time.Time
	durationS int
	ascentM   float64
	isReverse bool
	auditRide lifts.LiftRide
}

type stage3WindowSample struct {
	t         time.Time
	altitudeM *float64
	lat       *float64
	lng       *float64
}

const (
	osmSnapShapeMaxM        = 25.0
	stage3MinWindowS        = 30
	stage3MaxSampleGapS     = 75
	stage3ProximityM        = osmSnapShapeMaxM
	stage3MinMeanSpeedMS    = 0.4
	stage3MinPathLiftRatio  = 0.45
	stage3MaxPathLiftRatio  = 1.35
	stage3MinOSMLiftLengthM = 150.0
	stage3MinLineCoverage   = 0.70
	stage3EndpointFracTol   = 0.15
	stage3AscentScoreWeight = 10_000
)

// insertStage3SegmentEffortsBatched processes all Stage-3 plan entries with
// batched UNNEST INSERTs: one INSERT for segment_efforts and one INSERT for
// audit candidates, regardless of how many lifts are in the plan. The per-lift
// time-window reads (ST_DWithin) still run sequentially — batching them is not
// feasible because each query returns a variable-length row set.
//
// Returns the count of successfully processed lifts (those that passed the
// shape corridor, shape distance, ≥2 samples, and ≥30 s gates). Falls back
// to the single-row path for the rejected-window pre-check (still uses
// IsRejectedAnySourceInWindow per lift before the batch INSERT phase).
func insertStage3SegmentEffortsBatched(
	ctx context.Context,
	db *database.DB,
	tx pgx.Tx,
	userID, activityID string,
	osmCandidates []lifts.OSMLiftCandidate,
	plans []lifts.Stage3PlanEntry,
) (int, error) {
	if len(plans) == 0 {
		return 0, nil
	}
	shown, _, err := database.ActivityEditWindow(ctx, tx, activityID, userID)
	if err != nil {
		return 0, fmt.Errorf("stage3 shown part: %w", err)
	}
	// Step 1: per-lift time-window reads and reject-filter pre-checks.
	// Collect the rows that will be batch-inserted.
	rows := make([]stage3Row, 0, len(plans))
	for _, plan := range plans {
		osm := osmCandidates[plan.OSMCandidateIdx]
		row, ok, err := readStage3WindowRow(ctx, db, userID, activityID, osm, shown)
		if err != nil {
			return 0, fmt.Errorf("stage3 window read: %w", err)
		}
		if !ok {
			continue
		}
		suppressed, err := db.IsRejectedAnySourceInWindow(ctx, activityID, row.startedAt, row.endedAt)
		if err != nil {
			return 0, fmt.Errorf("stage3 check rejected window: %w", err)
		}
		if suppressed {
			continue
		}
		rows = append(rows, row)
	}
	if len(rows) == 0 {
		return 0, nil
	}

	// Deduplicate on startedAt to avoid UNIQUE (activity_id, started_at)
	// conflicts in activity_lift_candidates. Two parallel OSM lifts whose
	// time-window queries return the same sample set produce identical
	// startedAt values. The batched INSERT uses ON CONFLICT DO UPDATE, so
	// the second row would silently overwrite the first lift's
	// segment_effort_id on the audit row — leaving the first segment_effort
	// orphaned and bypassing recomputeLiftStats deduplication.
	// We keep the first occurrence per startedAt (OSM candidate order is
	// stable, so this is deterministic across re-enrichment runs).
	{
		seen := make(map[string]struct{}, len(rows))
		deduped := rows[:0]
		for _, r := range rows {
			key := r.startedAt.UTC().Format("20060102T150405.999999999Z")
			if _, dup := seen[key]; dup {
				continue
			}
			seen[key] = struct{}{}
			deduped = append(deduped, r)
		}
		rows = deduped
	}

	// Step 2: batch INSERT segment_efforts via UNNEST.
	n := len(rows)
	ids := make([]string, n)
	activityIDs := make([]string, n)
	segIDs := make([]string, n)
	svIDs := make([]string, n)
	startedAts := make([]time.Time, n)
	durationSs := make([]int, n)
	distanceMs := make([]float64, n)
	ascentMs := make([]float64, n)
	isReverses := make([]bool, n)
	isMethodAOnlys := make([]bool, n)
	for i, r := range rows {
		ids[i] = r.effortID
		activityIDs[i] = activityID
		segIDs[i] = r.osm.SegmentID
		svIDs[i] = r.osm.SegmentVersionID
		startedAts[i] = r.startedAt
		durationSs[i] = r.durationS
		distanceMs[i] = r.osm.LengthM
		ascentMs[i] = r.ascentM
		isReverses[i] = r.isReverse
		isMethodAOnlys[i] = true
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO segment_efforts
			(id, activity_id, segment_id, segment_version_id, user_id,
			 started_at, elapsed_time_s, distance_m, elevation_gain_m,
			 is_reverse, sport_type, sub_type, in_leaderboard,
			 is_lift_segment_match, is_method_a_only, is_cable_hold_merge,
			 activity_trait_bucket_key, eligibility_policy_key, eligibility_policy_version, eligibility_source_hash)
		SELECT
			u.id, u.activity_id, u.segment_id, u.segment_version_id, a.user_id,
			u.started_at, u.elapsed_time_s, u.distance_m, u.elevation_gain_m,
			u.is_reverse, a.sport_type, COALESCE(NULLIF(a.sub_type, ''), 'generic'), false,
			true, u.is_method_a_only, false,
			eligibility.activity_trait_bucket_key, eligibility.policy_key, eligibility.policy_version, eligibility.source_hash
		FROM UNNEST(
			$1::uuid[], $2::uuid[], $3::uuid[], $4::uuid[],
			$5::timestamptz[], $6::int[], $7::float8[], $8::float8[],
			$9::bool[], $10::bool[]
		) AS u(id, activity_id, segment_id, segment_version_id,
		       started_at, elapsed_time_s, distance_m, elevation_gain_m,
		       is_reverse, is_method_a_only)
		JOIN activities a ON a.id = u.activity_id AND a.user_id = $11
		LEFT JOIN LATERAL (
			SELECT cep.activity_trait_bucket_key, cep.policy_key, cep.policy_version, cep.source_hash
			FROM activity_trait_projection atp
			JOIN target_course_eligibility_projection cep
			  ON cep.activity_trait_bucket_key = atp.activity_trait_bucket_key
			WHERE cep.target_kind = 'segment'
			  AND cep.target_id = u.segment_id
			  AND cep.target_version_id = u.segment_version_id
			  AND cep.match_allowed
			  AND atp.sport_type = CASE
				WHEN lower(trim(COALESCE(a.sport_type, ''))) IN ('', 'unknown') THEN 'generic'
				ELSE lower(trim(a.sport_type))
			  END
			  AND atp.sub_type = CASE
				WHEN lower(trim(COALESCE(a.sub_type, ''))) IN ('', 'generic') THEN '_'
				ELSE lower(trim(a.sub_type))
			  END
			  AND atp.is_indoor = COALESCE(a.is_indoor, false)
			  AND atp.is_virtual = COALESCE(a.is_virtual, false)
			  AND atp.is_electric = COALESCE(a.is_electric, false)
			ORDER BY cep.policy_version DESC
			LIMIT 1
		) eligibility ON true
		ON CONFLICT DO NOTHING
	`, ids, activityIDs, segIDs, svIDs,
		startedAts, durationSs, distanceMs, ascentMs,
		isReverses, isMethodAOnlys, userID)
	if err != nil {
		return 0, fmt.Errorf("stage3 batch segment_efforts insert: %w", err)
	}

	// Step 3: batch INSERT audit candidates.
	auEndedAts := make([]time.Time, n)
	auConfidences := make([]string, n)
	for i, r := range rows {
		auEndedAts[i] = r.endedAt
		auConfidences[i] = "high"
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO activity_lift_candidates
			(activity_id, started_at, ended_at, duration_s, ascent_m, descent_m, distance_m,
			 confidence, confirmed, source, segment_effort_id)
		SELECT $1, u.started_at, u.ended_at, u.duration_s, u.ascent_m, 0, u.distance_m,
		       u.confidence, false, 'osm', u.segment_effort_id
		FROM UNNEST(
			$2::timestamptz[], $3::timestamptz[], $4::int[],
			$5::float8[], $6::float8[], $7::text[], $8::uuid[]
		) AS u(started_at, ended_at, duration_s, ascent_m, distance_m, confidence, segment_effort_id)
		WHERE EXISTS (SELECT 1 FROM activities a WHERE a.id = $1 AND a.user_id = $9)
		ON CONFLICT (activity_id, started_at) DO UPDATE
		SET source = EXCLUDED.source,
		    segment_effort_id = EXCLUDED.segment_effort_id,
		    confirmed = EXCLUDED.confirmed
	`, activityID,
		startedAts, auEndedAts, durationSs,
		ascentMs, distanceMs, auConfidences, ids,
		userID)
	if err != nil {
		return 0, fmt.Errorf("stage3 batch audit candidate insert: %w", err)
	}

	return len(rows), nil
}

// readStage3WindowRow runs the per-lift time-window read for one OSM lift:
// extracts samples of the shown part within the OSM shape corridor, derives
// duration/ascent/bearing/isReverse, and rejects runs whose line shape
// diverges from the OSM lift beyond the snap shape cap.
// Returns (row, true, nil) on success, (zero, false, nil) when the lift
// does not pass the 30s / ≥2 samples floor, or (zero, false, err) on DB error.
func readStage3WindowRow(
	ctx context.Context,
	db *database.DB,
	userID, activityID string,
	osm lifts.OSMLiftCandidate,
	shown editor.Window,
) (stage3Row, bool, error) {
	bounds, args := database.EditWindowSQL(shown, []any{activityID, osm.OSMID, userID, stage3ProximityM})
	dbRows, err := db.Pool.Query(ctx, `
		SELECT ast.time, ast.altitude_m, ast.lat, ast.lng
		FROM activity_streams ast
		JOIN activities a ON a.id = ast.activity_id
		WHERE ast.activity_id = $1
		  AND a.user_id = $3
		  AND ast.lat IS NOT NULL
		  AND ST_DWithin(
				ST_SetSRID(ST_MakePoint(ast.lng, ast.lat), 4326)::geography,
				(SELECT geom::geography FROM osm_lifts WHERE osm_id = $2 ORDER BY (name IS NULL), (aerialway IS NULL), ST_Length(geom) DESC, COALESCE(source_region, '') LIMIT 1),
				$4
			  )`+bounds+`
			ORDER BY ast.time
	`, args...)
	if err != nil {
		return stage3Row{}, false, fmt.Errorf("time-window query: %w", err)
	}
	var pts []stage3WindowSample
	for dbRows.Next() {
		var r stage3WindowSample
		if err := dbRows.Scan(&r.t, &r.altitudeM, &r.lat, &r.lng); err != nil {
			dbRows.Close()
			return stage3Row{}, false, fmt.Errorf("scan: %w", err)
		}
		pts = append(pts, r)
	}
	dbRows.Close()
	if err := dbRows.Err(); err != nil {
		return stage3Row{}, false, fmt.Errorf("rows: %w", err)
	}
	if len(pts) < 2 {
		return stage3Row{}, false, nil
	}
	var best stage3Row
	var bestScore float64
	haveBest := false
	for _, run := range splitStage3WindowRuns(pts) {
		shape, ok, err := stage3RunShapeMetrics(ctx, db, osm.OSMID, run)
		if err != nil {
			return stage3Row{}, false, err
		}
		if !ok || shape.deviationM > osmSnapShapeMaxM || !stage3RunCoversLift(shape) {
			continue
		}
		row, ok := stage3RowFromWindowRun(run, osm)
		if !ok {
			continue
		}
		score := row.ascentM*stage3AscentScoreWeight + float64(row.durationS)
		if !haveBest || score > bestScore {
			best = row
			bestScore = score
			haveBest = true
		}
	}
	if !haveBest {
		return stage3Row{}, false, nil
	}
	return best, true, nil
}

type stage3ShapeMetrics struct {
	deviationM float64
	startFrac  float64
	endFrac    float64
}

func stage3RunCoversLift(m stage3ShapeMetrics) bool {
	minFrac := math.Min(m.startFrac, m.endFrac)
	maxFrac := math.Max(m.startFrac, m.endFrac)
	return maxFrac-minFrac >= stage3MinLineCoverage &&
		minFrac <= stage3EndpointFracTol &&
		maxFrac >= 1-stage3EndpointFracTol
}

func stage3RunShapeMetrics(ctx context.Context, db *database.DB, osmID int64, pts []stage3WindowSample) (stage3ShapeMetrics, bool, error) {
	wkt := stage3RunLineStringWKT(pts)
	if wkt == "" {
		return stage3ShapeMetrics{}, false, nil
	}
	var metrics stage3ShapeMetrics
	err := db.Pool.QueryRow(ctx, `
		WITH route AS (
			SELECT ST_GeomFromText($1, 4326) AS geom
		),
		route_points AS (
			SELECT (dp).geom AS geom
			FROM route,
			LATERAL ST_DumpPoints(ST_Segmentize(route.geom::geography, 10)::geometry) AS dp
		)
		SELECT
			COALESCE((
				SELECT MAX(ST_Distance(rp.geom::geography, l.geom::geography))
				FROM route_points rp
			), 0) AS deviation_m,
			ST_LineLocatePoint(l.geom, ST_StartPoint(route.geom)) AS start_frac,
			ST_LineLocatePoint(l.geom, ST_EndPoint(route.geom)) AS end_frac
		FROM osm_lifts l, route
		WHERE l.osm_id = $2
		ORDER BY (l.name IS NULL), (l.aerialway IS NULL), ST_Length(l.geom) DESC, COALESCE(l.source_region, '')
		LIMIT 1
	`, wkt, osmID).Scan(&metrics.deviationM, &metrics.startFrac, &metrics.endFrac)
	if err != nil {
		if err == pgx.ErrNoRows {
			return stage3ShapeMetrics{}, false, nil
		}
		return stage3ShapeMetrics{}, false, fmt.Errorf("stage3 shape query: %w", err)
	}
	return metrics, true, nil
}

func stage3RunLineStringWKT(pts []stage3WindowSample) string {
	parts := make([]string, 0, len(pts))
	for _, p := range pts {
		if p.lat == nil || p.lng == nil {
			continue
		}
		parts = append(parts, fmt.Sprintf("%.7f %.7f", *p.lng, *p.lat))
	}
	if len(parts) < 2 {
		return ""
	}
	return "LINESTRING(" + strings.Join(parts, ",") + ")"
}

func splitStage3WindowRuns(pts []stage3WindowSample) [][]stage3WindowSample {
	if len(pts) == 0 {
		return nil
	}
	runs := make([][]stage3WindowSample, 0, 1)
	start := 0
	for i := 1; i < len(pts); i++ {
		if pts[i].t.Sub(pts[i-1].t).Seconds() > stage3MaxSampleGapS {
			runs = append(runs, pts[start:i])
			start = i
		}
	}
	runs = append(runs, pts[start:])
	return runs
}

func stage3RowFromWindowRun(pts []stage3WindowSample, osm lifts.OSMLiftCandidate) (stage3Row, bool) {
	if len(pts) < 2 {
		return stage3Row{}, false
	}
	if osm.LengthM < stage3MinOSMLiftLengthM {
		return stage3Row{}, false
	}
	startedAt := pts[0].t
	endedAt := pts[len(pts)-1].t
	durationS := int(endedAt.Sub(startedAt).Seconds())
	if durationS < stage3MinWindowS {
		return stage3Row{}, false
	}
	if osm.LengthM > 0 && osm.LengthM/float64(durationS) < stage3MinMeanSpeedMS {
		return stage3Row{}, false
	}
	if pathLengthM := stage3PathLengthM(pts); osm.LengthM > 0 && pathLengthM > 0 {
		ratio := pathLengthM / osm.LengthM
		if ratio < stage3MinPathLiftRatio || ratio > stage3MaxPathLiftRatio {
			return stage3Row{}, false
		}
	}
	var ascentM float64
	if first, last := pts[0].altitudeM, pts[len(pts)-1].altitudeM; first != nil && last != nil && *last > *first {
		ascentM = *last - *first
	}
	var trackBearing float64
	if first, last := pts[0], pts[len(pts)-1]; first.lat != nil && last.lat != nil && first.lng != nil && last.lng != nil {
		trackBearing = lifts.BearingDeg(*first.lat, *first.lng, *last.lat, *last.lng)
	}
	isReverse := lifts.IsReverseHeading(trackBearing, osm.BearingDeg)
	row := stage3Row{
		effortID:  uuid.NewString(),
		osm:       osm,
		startedAt: startedAt,
		endedAt:   endedAt,
		durationS: durationS,
		ascentM:   ascentM,
		isReverse: isReverse,
		auditRide: lifts.LiftRide{
			StartedAt:  startedAt,
			EndedAt:    endedAt,
			DurationS:  durationS,
			AscentM:    ascentM,
			DescentM:   0,
			DistanceM:  osm.LengthM,
			Confidence: "high",
		},
	}
	return row, true
}

func stage3PathLengthM(pts []stage3WindowSample) float64 {
	var length float64
	var prev *stage3WindowSample
	for i := range pts {
		p := &pts[i]
		if p.lat == nil || p.lng == nil {
			continue
		}
		if prev != nil && prev.lat != nil && prev.lng != nil {
			length += lifts.Haversine(*prev.lat, *prev.lng, *p.lat, *p.lng)
		}
		prev = p
	}
	return length
}
