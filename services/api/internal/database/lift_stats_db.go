package database

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/bestefforts"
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
// A ride of several lifts (Stage 2 cable-hold merge: one canonical effort with
// N audit-rows) counts as a whole while the user has confirmed at least one of
// them and not rejected it, and not at all once all are rejected. The
// detection keeps that: it stores such a ride again and leaves its rejected
// lifts linked to it. A JOIN on segment_effort_id would N-fold the count. An
// effort without any audit-row (pre-audit-row data) is counted.
type recomputeOpts struct {
	skipGearRefresh  bool
	derivedFollows   bool
	bulk             bool
	liftRangesQueued bool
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

// WithDerivedFollows is for callers that recompute the results derived from the
// stream themselves afterwards, so a change of the lifts queues nothing.
func WithDerivedFollows() RecomputeOpt {
	return func(o *recomputeOpts) { o.derivedFollows = true }
}

// WithQueuedLiftRangeChange starts a derived recompute already queued in the
// transaction that replaced the counted lift intervals, even if the lift
// totals are unchanged. Aggregate changes still supersede earlier requests.
func WithQueuedLiftRangeChange() RecomputeOpt {
	return func(o *recomputeOpts) { o.liftRangesQueued = true }
}

// WithBulk marks a run over many activities (TotalsOptions.Bulk).
func WithBulk() RecomputeOpt {
	return func(o *recomputeOpts) { o.bulk = true }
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

	gearIDs, queued, err := db.recomputeLiftStatsTx(ctx, tx, userID, activityID, opts...)
	if err != nil {
		return err
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("recompute lift stats: commit: %w", err)
	}

	db.afterLiftStatsCommit(ctx, userID, activityID, gearIDs)
	if queued {
		db.StartQueuedRecompute(ctx, userID)
	}
	return nil
}

// recomputeLiftStatsTx executes the lift-stats UPDATE plus the dependent
// gear-stats refresh inside the supplied transaction. If the lifts that count
// changed, it queues the recompute of the derived results, because the best
// efforts leave these lifts out, and returns queued; the caller starts it after
// its commit (StartQueuedRecompute). It does NOT begin or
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
) (gearIDs []string, queued bool, err error) {
	var cfg recomputeOpts
	for _, opt := range opts {
		opt(&cfg)
	}

	var changed bool
	err = tx.QueryRow(ctx, liftStatsUpdateSQL(lifts.AutoConfirmHeuristic), activityID, userID).Scan(&changed)
	if errors.Is(err, pgx.ErrNoRows) {
		// No matching activity (deleted or wrong user) — nothing to refresh.
		// The caller's outer-Tx candidate UPDATE will independently see
		// pgx.ErrNoRows on its RETURNING and skip this path entirely.
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("recompute lift stats: %w", err)
	}

	if !cfg.skipGearRefresh {
		gearIDs, err = db.refreshActivityGearStatsTx(ctx, tx, userID, activityID)
		if err != nil {
			return nil, false, fmt.Errorf("recompute lift stats: refresh gear stats: %w", err)
		}
	}
	queued = cfg.needsDerivedRecompute(changed)
	if changed && !cfg.derivedFollows {
		if err := enqueueDerivedRecomputeTx(ctx, tx, activityID, userID, cfg.bulk); err != nil {
			return nil, false, fmt.Errorf("recompute lift stats: %w", err)
		}
	}
	return gearIDs, queued, nil
}

func (o recomputeOpts) needsDerivedRecompute(aggregatesChanged bool) bool {
	return !o.derivedFollows && (aggregatesChanged || o.liftRangesQueued)
}

// countedSnappedLiftsSQL selects the rides of an activity on imported lifts
// that count, countedHeuristicLiftsSQL the ones that only the heuristic found.
// Together they are the lifts that count, each once. activity is an expression
// for the id of the activity; the caller checks the owner. The totals of the
// activity and the best efforts both build on them.
//
// The ascent and descent of a ride on an imported lift are those of its
// candidates, which hold both as recorded. An effort without candidates only
// knows its ascent. se.is_reverse says how the map draws the lift and nothing
// about up or down.
func countedSnappedLiftsSQL(activity string) string {
	return `
		SELECT se.started_at, se.started_at + make_interval(secs => se.elapsed_time_s) AS ended_at,
		       se.elapsed_time_s AS duration_s, se.distance_m,
		       COALESCE(recorded.ascent_m, se.elevation_gain_m) AS ascent_m,
		       recorded.descent_m
		FROM segment_efforts se
		JOIN segments s ON s.id = se.segment_id
		LEFT JOIN (` + liftRideMetersSQL(activity) + `) recorded ON recorded.id = se.id
		WHERE se.activity_id = ` + activity + ` AND ` + ImportedLiftSQL("s") + `
		  AND se.superseded_at IS NULL
		  AND (
			EXISTS (
				SELECT 1 FROM activity_lift_candidates alc
				WHERE alc.segment_effort_id = se.id AND alc.activity_id = se.activity_id
				  AND alc.confirmed = true
				  AND NOT alc.rejected_by_user
			)
			OR NOT EXISTS (
				SELECT 1 FROM activity_lift_candidates alc
				WHERE alc.segment_effort_id = se.id AND alc.activity_id = se.activity_id
			)
		  )`
}

// liftRideMetersSQL selects the ascent and descent of the rides of an activity
// on imported lifts, by the id of the effort: the sum of their lifts. Lifts of
// one ride can overlap if a later detection found the ride with other times.
// The time they share counts for the earliest one, and the others contribute
// the share of their meters that belongs to the rest of their time.
func liftRideMetersSQL(activity string) string {
	return `
		SELECT part.segment_effort_id AS id,
		       SUM(part.ascent_m * part.share) AS ascent_m, SUM(part.descent_m * part.share) AS descent_m
		FROM (
			SELECT lift.segment_effort_id, lift.ascent_m, lift.descent_m,
			       CASE WHEN lift.counted_until > lift.started_at
			            THEN GREATEST(EXTRACT(EPOCH FROM lift.ended_at - lift.counted_until) / NULLIF(EXTRACT(EPOCH FROM lift.ended_at - lift.started_at), 0), 0)::float8
			            ELSE 1 END AS share
			FROM (
				SELECT alc.segment_effort_id, alc.started_at, alc.ended_at, alc.ascent_m, alc.descent_m,
				       MAX(alc.ended_at) OVER (PARTITION BY alc.segment_effort_id ORDER BY alc.started_at, alc.id
				                               ROWS BETWEEN UNBOUNDED PRECEDING AND 1 PRECEDING) AS counted_until
				FROM activity_lift_candidates alc
				WHERE alc.activity_id = ` + activity + ` AND alc.segment_effort_id IS NOT NULL
			) lift
		) part
		GROUP BY part.segment_effort_id`
}

// liftNotRejectedSQL returns the condition that the ride of lift, an alias of
// activity_lift_candidates, is not rejected. A ride of several lifts is only
// rejected with all of them.
func liftNotRejectedSQL(lift string) string {
	return `(NOT ` + lift + `.rejected_by_user OR EXISTS (
		SELECT 1 FROM activity_lift_candidates other
		WHERE other.activity_id = ` + lift + `.activity_id AND other.segment_effort_id = ` + lift + `.segment_effort_id
		  AND NOT other.rejected_by_user))`
}

// With countUnconfirmed, candidates count before the user has confirmed them
// (lifts.AutoConfirmHeuristic).
func countedHeuristicLiftsSQL(activity string, countUnconfirmed bool) string {
	// Confirm-gate. lifts.AutoConfirmHeuristic is a package-level var (not a
	// const) so this branch stays reachable for static analysis even while the
	// default is false; flipping it to true would still require recompile +
	// redeploy, and previously-unconfirmed candidates become visible in
	// activities.lift_* only once their activities are recomputed, for example
	// by enriching them again. /lifts/recalculate-all is not that backfill: it
	// reaches only activities with a rejected candidate.
	// See lifts/config.go for the future settings-key migration note.
	confirmedFilter := "AND confirmed = true"
	if countUnconfirmed {
		confirmedFilter = ""
	}
	return `
		SELECT started_at, ended_at, duration_s, ascent_m, descent_m, distance_m
		FROM activity_lift_candidates
		WHERE activity_id = ` + activity + ` ` + confirmedFilter + ` AND segment_effort_id IS NULL
		  AND source = 'heuristic'
		  AND NOT rejected_by_user`
}

// liftStatsUpdateSQL returns the statement that writes the lift totals of
// activity $1, owned by user $2, and returns whether they changed. Totals that
// were never written count as none.
func liftStatsUpdateSQL(countUnconfirmed bool) string {
	// Each of the two sources is read once and yields all five totals. One
	// subquery per column would visit segment_efforts five times, and every
	// visit is planned for each time partition of that table.
	return `
		UPDATE activities SET
			(lift_count, lift_duration_s, lift_ascent_m, lift_descent_m, lift_distance_m) = (
				SELECT snapped.n + heuristic.n,
				       snapped.duration_s + heuristic.duration_s,
				       snapped.ascent_m + heuristic.ascent_m,
				       snapped.descent_m + heuristic.descent_m,
				       snapped.distance_m + heuristic.distance_m
				FROM (
					SELECT COUNT(*) AS n,
					       COALESCE(SUM(l.duration_s), 0) AS duration_s,
					       COALESCE(SUM(l.ascent_m), 0) AS ascent_m,
					       COALESCE(SUM(l.descent_m), 0) AS descent_m,
					       COALESCE(SUM(l.distance_m), 0) AS distance_m
					FROM (` + countedSnappedLiftsSQL("$1") + `) l
				) snapped, (
					SELECT COUNT(*) AS n,
					       COALESCE(SUM(l.duration_s), 0) AS duration_s,
					       COALESCE(SUM(l.ascent_m), 0) AS ascent_m,
					       COALESCE(SUM(l.descent_m), 0) AS descent_m,
					       COALESCE(SUM(l.distance_m), 0) AS distance_m
					FROM (` + countedHeuristicLiftsSQL("$1", countUnconfirmed) + `) l
				) heuristic
			)
		WHERE id = $1 AND user_id = $2
		RETURNING (COALESCE(old.lift_count, 0), COALESCE(old.lift_duration_s, 0), COALESCE(old.lift_ascent_m, 0), COALESCE(old.lift_descent_m, 0), COALESCE(old.lift_distance_m, 0))
		          IS DISTINCT FROM
		          (new.lift_count, new.lift_duration_s, new.lift_ascent_m, new.lift_descent_m, new.lift_distance_m)`
}

// loadCountedLifts returns the times of the lifts that count, by activity.
func loadCountedLifts(ctx context.Context, q Querier, activityIDs []string) (map[string][]bestefforts.TimeRange, error) {
	rides := make(map[string][]bestefforts.TimeRange, len(activityIDs))
	if len(activityIDs) == 0 {
		return rides, nil
	}
	rows, err := q.Query(ctx, `
		SELECT a.id, l.started_at, l.ended_at
		FROM unnest($1::uuid[]) a(id)
		CROSS JOIN LATERAL (
			SELECT started_at, ended_at FROM (`+countedSnappedLiftsSQL("a.id")+`) snapped
			UNION ALL
			SELECT started_at, ended_at FROM (`+countedHeuristicLiftsSQL("a.id", lifts.AutoConfirmHeuristic)+`) heuristic
		) l
		ORDER BY a.id, l.started_at, l.ended_at`, activityIDs)
	if err != nil {
		return nil, fmt.Errorf("load counted lifts: %w", err)
	}
	var id string
	var ride bestefforts.TimeRange
	_, err = pgx.ForEachRow(rows, []any{&id, &ride.Start, &ride.End}, func() error {
		rides[id] = append(rides[id], ride)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("load counted lifts: %w", err)
	}
	return rides, nil
}

// CountedLiftRangesTx reads the same ordered lift intervals as best efforts.
// A lift-row replacement reads them before and after the change in its Tx.
func CountedLiftRangesTx(ctx context.Context, tx pgx.Tx, activityID string) ([]bestefforts.TimeRange, error) {
	rides, err := loadCountedLifts(ctx, tx, []string{activityID})
	return rides[activityID], err
}

func countedLiftRangesChanged(before, after []bestefforts.TimeRange) bool {
	return !slices.EqualFunc(before, after, func(a, b bestefforts.TimeRange) bool {
		return a.Start.Equal(b.Start) && a.End.Equal(b.End)
	})
}

// QueueCountedLiftRangeChangeTx records a change of the intervals within the
// same transaction as the replacement. Equal aggregate sums do not imply
// equal intervals, so the derived results can need recomputation even then.
// The caller starts the queued work after refreshing the lift totals.
func QueueCountedLiftRangeChangeTx(ctx context.Context, tx pgx.Tx, userID, activityID string, before []bestefforts.TimeRange, bulk bool) (bool, error) {
	after, err := CountedLiftRangesTx(ctx, tx, activityID)
	if err != nil {
		return false, err
	}
	if !countedLiftRangesChanged(before, after) {
		return false, nil
	}
	if err := enqueueDerivedRecomputeTx(ctx, tx, activityID, userID, bulk); err != nil {
		return false, err
	}
	return true, nil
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
	gearIDs, err := loadGearIDsForUsageActivities(ctx, tx, []string{activityID}, userID, false)
	if err != nil {
		return nil, fmt.Errorf("read activity gear assignments: %w", err)
	}
	if err := db.refreshGearAndDependentUsageStatsOwnerVerifiedOn(ctx, tx, gearIDs...); err != nil {
		return nil, fmt.Errorf("update gear usage stats (gear_ids=%v): %w", gearIDs, err)
	}
	return gearIDs, nil
}

// RecomputeLiftStats is the exported entry-point for the enrichment adapter.
// Pass WithSkipGearRefresh() to suppress the per-activity gear-stats refresh
// when the caller handles gear stats in bulk (e.g. the backfill CLI).
func (db *DB) RecomputeLiftStats(ctx context.Context, userID, activityID string, opts ...RecomputeOpt) error {
	return db.recomputeLiftStats(ctx, userID, activityID, opts...)
}
