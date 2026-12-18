package database

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/enrichment/lifts"
)

// recomputeLiftStats recomputes activities.lift_* columns. OSM-snap
// dedup contract: every reviewed lift counted exactly once across the two
// storage layers — segment_efforts (Stage 1/2/3 of the snap pipeline, counted
// only after a confirmed audit row exists) + activity_lift_candidates
// (heuristic-only, user-confirmed).
//
// The dedup discriminator is `segment_effort_id IS NULL`: heuristic
// candidates that were also snapped to OSM in Stage 1/2 carry
// segment_effort_id pointing at the corresponding segment_efforts row, so
// the heuristic-only sub-query excludes them and they are counted only via
// the segment_efforts arm. Same goes for Stage 2 cable-hold merges (N audit
// candidates → 1 segment_effort) and Stage 3 method-A-only inserts
// (1 audit candidate → 1 segment_effort).
//
// soft-reject review: the segment_efforts arm filters out
// efforts whose audit-row has been soft-rejected by the user. The predicate
// is "NOT EXISTS a rejected audit-row referencing this effort" rather than
// a JOIN on segment_effort_id — Stage 2 cable-hold merges produce one
// canonical effort with N audit-rows, and a JOIN would N-fold the count
// of every kept merge. The NOT EXISTS form is also correct for
// segment_efforts that have no audit-row at all (pre-audit-row data): the
// sub-select returns zero rows, the predicate is true, the effort is
// counted normally.
type recomputeOpts struct {
	skipGearRefresh bool
}

type recomputeOpt func(*recomputeOpts)

func skipGearRefresh() recomputeOpt {
	return func(o *recomputeOpts) { o.skipGearRefresh = true }
}

// WithSkipGearRefresh returns a RecomputeOpt that suppresses the per-activity
// gear-stats refresh inside RecomputeLiftStats. Use this in bulk-recompute
// paths (e.g. the backfill CLI) where a single UpdateGearStats call per
// affected gear replaces N redundant per-activity refreshes.
func WithSkipGearRefresh() RecomputeOpt {
	return func(o *recomputeOpts) { o.skipGearRefresh = true }
}

// RecomputeOpt is a functional option for RecomputeLiftStats.
type RecomputeOpt = recomputeOpt

func (db *DB) recomputeLiftStats(ctx context.Context, userID, activityID string, opts ...recomputeOpt) error {
	// F6 fix: UPDATE activities.lift_* and the dependent gear-stats refresh
	// must commit atomically. Pre-fix the UPDATE ran on db.Pool (auto-commit)
	// and refreshActivityGearStats opened a separate Tx — on gear-refresh
	// failure the lift stats stayed committed, gear totals went stale, and
	// the error was only slog.Warn'd while the caller received nil. Now both
	// statements share one Tx; on any failure both roll back and the caller
	// gets the error.
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("recompute lift stats: begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // Rollback after Commit is a no-op

	gearIDs, err := db.recomputeLiftStatsTx(ctx, tx, userID, activityID, opts...)
	if err != nil {
		return err
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("recompute lift stats: commit: %w", err)
	}

	db.afterLiftStatsCommit(ctx, userID, activityID, gearIDs)
	return nil
}

// recomputeLiftStatsTx executes the lift-stats UPDATE plus the dependent
// gear-stats refresh inside the supplied transaction. It does NOT begin or
// commit the transaction — the caller owns the Tx lifecycle. It also does
// NOT run the post-commit sanity probe (warnIfLiftAggregatesExceedRaw):
// the probe is a read-only diagnostic that must run after the outer commit,
// so the caller is responsible for invoking it once its own commit succeeds.
//
// ConfirmLiftCandidate
// and RejectLiftCandidate use this variant so the candidate-flag UPDATE
// and the activities.lift_* UPDATE commit atomically. Pre-fix the candidate
// flag was committed as auto-commit and recomputeLiftStats opened its own
// Tx; if recompute failed, the candidate stayed flipped while activities.
// lift_* and gear stats remained stale.
//
// The heuristic-only arm filters on `segment_effort_id IS NULL` AND
// `source = 'heuristic'`.
// Without the source filter, an OSM-source row whose segment_effort_id has
// been NULLed out (e.g. lift_enrich.go's F5 fix when re-enrichment removes
// the segment_effort while preserving the rejected audit row, then a later
// /lifts/recalculate-all clears the reject flag) would be miscounted via
// the heuristic arm even though no segment_effort exists. The OSM arm is
// driven by segment_efforts JOIN segments, so source='osm' rows without
// segment_efforts are correctly excluded by both arms after this fix.
func (db *DB) recomputeLiftStatsTx(
	ctx context.Context,
	tx pgx.Tx,
	userID, activityID string,
	opts ...recomputeOpt,
) ([]string, error) {
	var cfg recomputeOpts
	for _, opt := range opts {
		opt(&cfg)
	}

	// Confirm-gate. lifts.AutoConfirmHeuristic is a package-level var (not a
	// const) so this branch stays reachable for static analysis even while the
	// default is false; flipping it to true would still require recompile +
	// redeploy + a /lifts/recalculate-all backfill across the corpus before
	// previously-unconfirmed candidates become visible in activities.lift_*.
	// See lifts/config.go for the future settings-key migration note.
	confirmedFilter := "AND confirmed = true"
	if lifts.AutoConfirmHeuristic {
		confirmedFilter = ""
	}
	segmentEffortReviewFilter := `
				  AND NOT EXISTS (
					SELECT 1 FROM activity_lift_candidates alc
					WHERE alc.segment_effort_id = se.id AND alc.rejected_by_user = true
				  )
				  AND (
					EXISTS (
						SELECT 1 FROM activity_lift_candidates alc
						WHERE alc.segment_effort_id = se.id
						  AND alc.confirmed = true
						  AND NOT alc.rejected_by_user
					)
					OR NOT EXISTS (
						SELECT 1 FROM activity_lift_candidates alc
						WHERE alc.segment_effort_id = se.id
					)
				  )`

	query := fmt.Sprintf(`
		UPDATE activities SET
			lift_count = (
				SELECT COUNT(*) FROM segment_efforts se
				JOIN segments s ON s.id = se.segment_id
				WHERE se.activity_id = $1 AND s.segment_type = 'lift'
				  %s
			) + (
				SELECT COUNT(*) FROM activity_lift_candidates
				WHERE activity_id = $1 %s AND segment_effort_id IS NULL
				  AND source = 'heuristic'
				  AND NOT rejected_by_user
			),
			lift_duration_s = (
				SELECT COALESCE(SUM(se.elapsed_time_s), 0) FROM segment_efforts se
				JOIN segments s ON s.id = se.segment_id
				WHERE se.activity_id = $1 AND s.segment_type = 'lift'
				  %s
			) + (
				SELECT COALESCE(SUM(duration_s), 0) FROM activity_lift_candidates
				WHERE activity_id = $1 %s AND segment_effort_id IS NULL
				  AND source = 'heuristic'
				  AND NOT rejected_by_user
			),
			lift_ascent_m = (
				SELECT COALESCE(SUM(CASE WHEN NOT se.is_reverse THEN se.elevation_gain_m ELSE 0 END), 0)
				FROM segment_efforts se
				JOIN segments s ON s.id = se.segment_id
				WHERE se.activity_id = $1 AND s.segment_type = 'lift'
				  %s
			) + (
				SELECT COALESCE(SUM(ascent_m), 0) FROM activity_lift_candidates
				WHERE activity_id = $1 %s AND segment_effort_id IS NULL
				  AND source = 'heuristic'
				  AND NOT rejected_by_user
			),
			lift_descent_m = (
				SELECT COALESCE(SUM(CASE WHEN se.is_reverse THEN se.elevation_gain_m ELSE 0 END), 0)
				FROM segment_efforts se
				JOIN segments s ON s.id = se.segment_id
				WHERE se.activity_id = $1 AND s.segment_type = 'lift'
				  %s
			) + (
				SELECT COALESCE(SUM(descent_m), 0) FROM activity_lift_candidates
				WHERE activity_id = $1 %s AND segment_effort_id IS NULL
				  AND source = 'heuristic'
				  AND NOT rejected_by_user
			),
			lift_distance_m = (
				SELECT COALESCE(SUM(se.distance_m), 0) FROM segment_efforts se
				JOIN segments s ON s.id = se.segment_id
				WHERE se.activity_id = $1 AND s.segment_type = 'lift'
				  %s
			) + (
				SELECT COALESCE(SUM(distance_m), 0) FROM activity_lift_candidates
				WHERE activity_id = $1 %s AND segment_effort_id IS NULL
				  AND source = 'heuristic'
				  AND NOT rejected_by_user
			)
		WHERE id = $1 AND user_id = $2`,
		segmentEffortReviewFilter, confirmedFilter,
		segmentEffortReviewFilter, confirmedFilter,
		segmentEffortReviewFilter, confirmedFilter,
		segmentEffortReviewFilter, confirmedFilter,
		segmentEffortReviewFilter, confirmedFilter)

	tag, err := tx.Exec(ctx, query, activityID, userID)
	if err != nil {
		return nil, fmt.Errorf("recompute lift stats: %w", err)
	}
	if tag.RowsAffected() == 0 {
		// No matching activity (deleted or wrong user) — nothing to refresh.
		// The caller's outer-Tx candidate UPDATE will independently see
		// pgx.ErrNoRows on its RETURNING and skip this path entirely.
		return nil, nil
	}

	var gearIDs []string
	if !cfg.skipGearRefresh {
		gearIDs, err = db.refreshActivityGearStatsTx(ctx, tx, userID, activityID)
		if err != nil {
			return nil, fmt.Errorf("recompute lift stats: refresh gear stats: %w", err)
		}
	}
	return gearIDs, nil
}

func (db *DB) afterLiftStatsCommit(ctx context.Context, userID, activityID string, gearIDs []string) {
	if len(gearIDs) > 0 {
		slog.Debug("recomputeLiftStats: refreshed gear usage",
			"activity_id", activityID,
			"user_id", userID,
			"gear_count", len(gearIDs))
	}

	// Sanity probe runs after Commit: it is read-only and a probe-read failure
	// must not roll back a correct UPDATE. F9 fix: probe skips columns whose
	// raw counterpart is NULL to avoid spurious warnings on imports without
	// GPS / elevation data.
	db.warnIfLiftAggregatesExceedRaw(ctx, userID, activityID)
}

// warnIfLiftAggregatesExceedRaw logs a warning when the recomputed lift_*
// aggregates exceed the corresponding raw activity totals — a signal that
// the dedup/recompute query produced an impossible result.
//
// F9 fix: distance_m, elevation_gain_m, elevation_loss_m on activities are
// nullable (see migration 000003 — DOUBLE PRECISION without NOT NULL).
// Activities imported without GPS / elevation data carry NULL for those
// columns. The pre-fix probe COALESCE'd them to 0 and then warned when
// any non-zero lift_* aggregate "exceeded 0", producing alert-fatigue on
// every recompute for those activities. The probe now reads raw fields as
// nullable *float64 and only compares pairs where the raw value is NOT
// NULL — a NULL raw value means "we don't know the activity total" and
// the probe abstains rather than firing a false positive.
//
// lift_count is omitted from the probe by design: there is no raw
// counterpart to compare against ("activity total ride count" is not a
// stored column).
func (db *DB) warnIfLiftAggregatesExceedRaw(ctx context.Context, userID, activityID string) {
	var distM, ascentM, lossM *float64
	var liftDistM, liftAscentM, liftDescentM float64
	err := db.Pool.QueryRow(ctx, `
		SELECT distance_m, COALESCE(lift_distance_m, 0),
		       elevation_gain_m, COALESCE(lift_ascent_m, 0),
		       elevation_loss_m, COALESCE(lift_descent_m, 0)
		FROM activities
		WHERE id = $1 AND user_id = $2`, activityID, userID).Scan(
		&distM, &liftDistM, &ascentM, &liftAscentM, &lossM, &liftDescentM,
	)
	if err != nil {
		slog.Warn("recomputeLiftStats: lift sanity read failed",
			"activity_id", activityID,
			"user_id", userID,
			"error", err)
		return
	}
	// Only flag pairs where the raw column is known. A NULL raw column
	// means the activity carries no recorded total for that axis (e.g.
	// no GPS → distance_m IS NULL); comparing a real lift aggregate to
	// an unknown raw is meaningless and would always trip the warning.
	distExceeds := distM != nil && liftDistM > *distM
	ascentExceeds := ascentM != nil && liftAscentM > *ascentM
	descentExceeds := lossM != nil && liftDescentM > *lossM
	if distExceeds || ascentExceeds || descentExceeds {
		slog.Warn("lift aggregates exceed activity raw - possible enrichment defect",
			"activity_id", activityID,
			"user_id", userID,
			"distance_m", distM,
			"lift_distance_m", liftDistM,
			"ascent_m", ascentM,
			"lift_ascent_m", liftAscentM,
			"loss_m", lossM,
			"lift_descent_m", liftDescentM)
	}
}

// refreshActivityGearStatsTx refreshes gear totals for the activity's gear
// inside the caller-supplied transaction. F6 fix: previously this function
// opened its own Tx and swallowed errors via slog.Warn — when the gear
// refresh failed the just-committed lift_* update was left orphaned with
// stale gear totals and the caller received nil. The Tx is now passed in
// so the lift_* UPDATE and the gear UPDATE commit (or roll back) together,
// and any failure is returned to the caller.
//
// "No gear assigned" is not an error: the activity simply has no
// activity_gear_assignments rows, nothing to refresh, return nil.
func (db *DB) refreshActivityGearStatsTx(ctx context.Context, tx pgx.Tx, userID, activityID string) ([]string, error) {
	rows, err := tx.Query(ctx, `
		SELECT DISTINCT aga.gear_id::text
		FROM activity_gear_assignments aga
		JOIN activities a ON a.id = aga.activity_id
		WHERE aga.activity_id = $1
		  AND aga.user_id = $2
		  AND a.user_id = $2`, activityID, userID)
	if err != nil {
		return nil, fmt.Errorf("read activity gear assignments: %w", err)
	}
	defer rows.Close()

	var gearIDs []string
	for rows.Next() {
		var gearID string
		if err := rows.Scan(&gearID); err != nil {
			return nil, fmt.Errorf("scan activity gear assignment: %w", err)
		}
		gearIDs = append(gearIDs, gearID)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read activity gear assignments: %w", err)
	}
	rows.Close()

	for _, gearID := range gearIDs {
		if err := db.refreshGearAndDependentUsageStatsOwnerVerifiedOn(ctx, tx, gearID); err != nil {
			return nil, fmt.Errorf("update gear usage stats (gear_id=%s): %w", gearID, err)
		}
	}
	return gearIDs, nil
}

// RecomputeLiftStats is the exported entry-point for the enrichment adapter.
// Pass WithSkipGearRefresh() to suppress the per-activity gear-stats refresh
// when the caller handles gear stats in bulk (e.g. the backfill CLI).
func (db *DB) RecomputeLiftStats(ctx context.Context, userID, activityID string, opts ...RecomputeOpt) error {
	return db.recomputeLiftStats(ctx, userID, activityID, opts...)
}
