package database

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// liftAdvisoryLockNs is the high-half namespace tag for per-activity
// advisory locks coordinating concurrent lift-detection writes. The
// lift-detection enrichment pipeline (services/api/internal/enrichment/
// lift_enrich.go) uses the SAME constant under the exported name
// LiftEnrichAdvisoryLockNs — both code paths must hash to identical
// keys so that an in-progress enrichStreamLifts run blocks a concurrent
// InsertHeuristicCandidateIfNotRejected call (and vice versa) on the
// same activity_id.
//
// Keep this value in lockstep with services/api/internal/enrichment/
// lift_enrich.go's LiftEnrichAdvisoryLockNs constant. The mnemonic
// 0x4C494654 spells "LIFT" in ASCII.
const liftAdvisoryLockNs int64 = 0x4C494654

// liftAdvisoryLockKey derives the int64 advisory-lock key for one
// activity_id. The 32-bit FNV-1a hash of the UUID occupies the low
// half; the namespace tag occupies the high half. Mirrors
// LiftEnrichLockKey in services/api/internal/enrichment/lift_enrich.go
// so both packages compute the same key for the same activity.
func liftAdvisoryLockKey(activityID string) int64 {
	h := fnv.New32a()
	_, _ = h.Write([]byte(activityID))
	return (liftAdvisoryLockNs << 32) | int64(h.Sum32())
}

// validEnrichmentCols is the allowlist of column names that may be passed to
// UpdateEnrichmentFields / UpdateEnrichmentFieldsSafe. Any column not in this
// set is skipped with a warning log so that a future caller passing user-
// controlled input cannot inject arbitrary SQL identifiers.
var validEnrichmentCols = map[string]bool{
	// Scalar metrics (from importer/enrich.go buildEnrichFields / buildReplaceFields).
	// The governed totals (distance_m, elevation_gain_m, elevation_loss_m,
	// moving_time_s, avg_speed_ms, max_speed_ms) and their source mirrors
	// (distance_source, elevation_source) are deliberately absent: they are
	// written only by the totals write path (ApplyActivityTotalsTx);
	// TestValidEnrichmentColsExcludeGovernedTotals keeps them out.
	"avg_heart_rate":    true,
	"max_heart_rate":    true,
	"avg_power_w":       true,
	"max_power_w":       true,
	"avg_cadence":       true,
	"avg_temperature_c": true,
	"max_elevation_m":   true,
	"min_elevation_m":   true,
	"tss":               true,
	"has_gps":           true, "fit_sport_id": true, "fit_sub_sport_id": true,
	// Stage-1 enrichment fields (from enrichment/stage1.go)
	"time_of_day":          true,
	"sunrise_at":           true,
	"sunset_at":            true,
	"trimp":                true,
	"variability_index":    true,
	"efficiency_factor":    true,
	"aerobic_decoupling":   true,
	"intensity":            true,
	"start_city":           true,
	"start_state":          true,
	"start_country":        true,
	"start_country_code":   true,
	"end_city":             true,
	"end_country":          true,
	"end_country_code":     true,
	"title_auto":           true,
	"tags":                 true,
	"sub_type":             true,
	"exclude_from_heatmap": true,
	"sport_type":           true,
	"parsed_sport_type":    true,
	"parsed_sub_type":      true,
	"is_indoor":            true,
	"is_electric":          true,
	"is_virtual":           true,
	"is_commute":           true,
	// Activity metadata (manual activity, recompute, importers)
	"title":           true,
	"title_is_manual": true,
	"description":     true,
	// Timezone from GPS start position (tzf library)
	"timezone": true,
}

// UpdateEnrichmentFields updates enrichment-related fields on an activity.
// Always overwrites existing values — use UpdateEnrichmentFieldsSafe for lock-free fill-in semantics.
func (db *DB) UpdateEnrichmentFields(ctx context.Context, activityID string, fields map[string]any) error {
	return updateEnrichmentFieldsExec(ctx, db.Pool, activityID, fields)
}

// updateEnrichmentFieldsExec runs the UpdateEnrichmentFields SQL against any
// pgx querier (pool, tx, or the systemModifierTagSyncQuerier interface). This
// is the tx-aware path used by the WithSystemModifierTagSyncSuspended helper
// when a caller needs to write enrichment fields atomically alongside system
// modifier tag updates.
func updateEnrichmentFieldsExec(ctx context.Context, q systemModifierTagSyncQuerier, activityID string, fields map[string]any) error {
	if len(fields) == 0 {
		return nil
	}

	var sets []string
	var args []any
	args = append(args, activityID) // $1
	argIdx := 2

	for col, val := range fields {
		if !validEnrichmentCols[col] {
			slog.Warn("enrichment: unknown column skipped", "col", col)
			continue
		}
		sets = append(sets, fmt.Sprintf("%s = $%d", col, argIdx))
		args = append(args, val)
		argIdx++
	}
	if len(sets) == 0 {
		return nil
	}

	query := fmt.Sprintf("UPDATE activities SET %s WHERE id = $1", strings.Join(sets, ", "))
	if _, err := q.Exec(ctx, query, args...); err != nil {
		return fmt.Errorf("update enrichment fields: %w", err)
	}
	return nil
}

// UpdateEnrichmentFieldsSafe updates enrichment-related fields on an activity using
// COALESCE semantics: each column is only written if the existing DB value is NULL.
// This is safe for concurrent imports — parallel importers cannot overwrite each
// other's data and will never replace a real value with a zero/null.
func (db *DB) UpdateEnrichmentFieldsSafe(ctx context.Context, activityID string, fields map[string]any) error {
	if len(fields) == 0 {
		return nil
	}

	var sets []string
	var args []any
	args = append(args, activityID) // $1
	argIdx := 2

	for col, val := range fields {
		if !validEnrichmentCols[col] {
			slog.Warn("enrichment: unknown column skipped", "col", col)
			continue
		}
		// COALESCE(col, $N): keeps existing non-NULL value, writes $N only when NULL
		sets = append(sets, fmt.Sprintf("%s = COALESCE(%s, $%d)", col, col, argIdx))
		args = append(args, val)
		argIdx++
	}
	if len(sets) == 0 {
		return nil
	}

	query := fmt.Sprintf("UPDATE activities SET %s WHERE id = $1", strings.Join(sets, ", "))
	_, err := db.Pool.Exec(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("update enrichment fields safe: %w", err)
	}
	return nil
}

// GetLiftDetectionOverride returns the per-activity override pointers for
// lift detection. Returns (nil, nil, nil) when both DB columns are NULL.
// Caller must have verified ownership before calling.
func (db *DB) GetLiftDetectionOverride(ctx context.Context, activityID string) (osm, heuristic *bool, err error) {
	err = db.Pool.QueryRow(ctx,
		`SELECT lift_detection_osm_override, lift_detection_heuristic_override FROM activities WHERE id = $1`,
		activityID,
	).Scan(&osm, &heuristic)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, nil
	}
	return osm, heuristic, err
}

// SetLiftDetectionOverride writes the provided override values for an activity.
// Each pointer is applied independently: nil means "leave that column unchanged",
// non-nil means "write this value". A single UPDATE with COALESCE is used for
// atomicity — both columns are resolved in one statement.
//
// F2: scope by user_id as defence-in-depth — even though the handler verifies
// activity ownership before calling this, an explicit user_id check on the
// UPDATE prevents a TOCTOU race or future caller from mutating another user's
// row. F18: an extra IS DISTINCT FROM clause skips no-op UPDATEs (PUT with the
// already-stored values), which would otherwise dirty WAL and cache lines for
// nothing. Returns the number of rows actually updated.
func (db *DB) SetLiftDetectionOverride(ctx context.Context, userID, activityID string, osm, heuristic *bool) (int64, error) {
	tag, err := db.Pool.Exec(ctx, `
		UPDATE activities
		SET
			lift_detection_osm_override       = COALESCE($3, lift_detection_osm_override),
			lift_detection_heuristic_override = COALESCE($4, lift_detection_heuristic_override)
		WHERE id = $1
		  AND user_id = $2
		  AND (
		        lift_detection_osm_override       IS DISTINCT FROM COALESCE($3, lift_detection_osm_override)
		     OR lift_detection_heuristic_override IS DISTINCT FROM COALESCE($4, lift_detection_heuristic_override)
		  )
	`, activityID, userID, osm, heuristic)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// ResetLiftDetectionOverride sets both per-activity override columns to NULL,
// causing the pipeline to fall back to the user-level settings.
//
// F2: scoped by user_id (see SetLiftDetectionOverride note).
func (db *DB) ResetLiftDetectionOverride(ctx context.Context, userID, activityID string) error {
	_, err := db.Pool.Exec(ctx, `
		UPDATE activities
		SET lift_detection_osm_override = NULL, lift_detection_heuristic_override = NULL
		WHERE id = $1 AND user_id = $2
	`, activityID, userID)
	return err
}

// HasRunningLiftRecomputeJob reports whether a lift_recompute job with
// status IN ('running','queued') already exists for the given (userID,
// activityID) pair. Counting 'queued' is required because
// idx_bg_jobs_one_lift_recompute covers both states — the check must agree,
// otherwise a queued-but-not-yet-started job would slip past the 409 guard and
// then fail at InsertBackgroundJob with a unique_violation we'd have to
// translate back.
// Returns (true, &jobID, nil) when found; (false, nil, nil) when not found.
func (db *DB) HasRunningLiftRecomputeJob(ctx context.Context, userID, activityID string) (bool, *string, error) {
	var jobID string
	err := db.Pool.QueryRow(ctx, `
		SELECT id FROM background_jobs
		WHERE user_id = $1
		  AND entity_id = $2
		  AND job_type = 'lift_recompute'
		  AND status IN ('running', 'queued')
		LIMIT 1
	`, userID, activityID).Scan(&jobID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil, nil
	}
	if err != nil {
		return false, nil, err
	}
	return true, &jobID, nil
}

// HeuristicCandidateInput carries the fields needed for one heuristic lift
// candidate insert. Used by InsertHeuristicCandidateIfNotRejected.
//
// DescentM and DistanceM are stored as nullable DOUBLE PRECISION in the DB.
// F25 fix: passing zero stores 0 — NOT NULL — because the SQL binds the
// Go float64 value directly without a NULLIF wrapper. This matches the
// legacy insert path and is the intended behaviour: callers that
// genuinely have no descent/distance data should not pass this struct
// (or future callers can switch the fields to *float64 and add explicit
// nil-handling at the SQL site if NULL semantics are needed). A zero
// reading and an unknown reading are aggregated identically by the
// downstream recompute SUM, so the distinction is currently moot.
type HeuristicCandidateInput struct {
	StartedAt  time.Time
	EndedAt    time.Time
	DurationS  int
	AscentM    float64
	DescentM   float64
	DistanceM  float64
	Confidence string
}

// InsertHeuristicCandidateIfNotRejected inserts a heuristic candidate unless a
// rejected row already exists whose boundaries are within ±5 s of the new
// candidate's boundaries. The check uses per-boundary deltas rather than
// broad interval overlap — a candidate whose window merely overlaps a rejected
// one but has moved by more than 5 s on either edge is treated as a distinct
// detection and is not suppressed.
//
// The check and insert are collapsed into a single INSERT ... WHERE NOT EXISTS
// statement so there is no window for a concurrent reject to land between them.
//
// Returns true if a row was inserted, false if it was suppressed (matching
// rejected row) or already present (ON CONFLICT). Does not call
// recomputeLiftStats — callers are responsible for triggering recompute after
// all candidates for an activity have been processed.
//
// Symmetric reject-filter (paired with IsRejectedAnySourceInWindow): the
// NOT EXISTS sub-query here checks `rejected_by_user = true` WITHOUT a
// source filter, so a rejected row of either source ('osm' or 'heuristic')
// blocks a fresh heuristic re-insert in the same window. The OSM-snap path
// applies the same source-agnostic predicate via IsRejectedAnySourceInWindow
// inside the audit-row insert (insertAuditCandidate). The two predicates
// together encode a single rule: once a user soft-rejects a lift candidate
// at a window, no future detection — heuristic or OSM, in that window —
// re-creates it.
//
// History: an earlier asymmetric design (rejected heuristic blocked only
// heuristics, rejected OSM blocked both) leaked through the audit-row
// upsert: ON CONFLICT (activity_id, started_at) DO UPDATE flipped a
// rejected heuristic row to source='osm' but left rejected_by_user=true,
// after which IsOSMRejectedInWindow (source='osm' filter) saw it and
// silently blocked all future OSM snaps in that window — the inverse of
// the asymmetric intent. review surfaced
// this as F14 on commit 2062b1465 in branch feature/lift-detection-go.
// The fix is the symmetric design above.
//
// User-decision: when a user soft-rejects a lift candidate, the rejection
// persists across re-enrichment AND across OSM data imports — regardless
// of which detection source surfaces the lift again. (Confirmed by user
// in session 2026-05-08 during review
// follow-up.)
func (db *DB) InsertHeuristicCandidateIfNotRejected(
	ctx context.Context,
	userID, activityID string,
	in HeuristicCandidateInput,
) (bool, error) {
	// Serialize concurrent inserts on the same activity. The single
	// INSERT ... WHERE NOT EXISTS
	// statement is atomic against a stable rejected row (covered by the
	// existing TestInsertHeuristicCandidateIfNotRejected_… atomicity test),
	// but two concurrent INSERT statements with shifted started_at within the
	// ±5 s tolerance can BOTH observe "no rejected row exists yet" — neither
	// of those two inserts is a rejected row, so the WHERE NOT EXISTS guard
	// against rejects does not catch them. Without this lock both rows would
	// land. The advisory lock funnels these calls into single-file order so
	// that follow-up reject-and-reinsert sequences cannot interleave either.
	//
	// We share the SAME advisory-lock namespace as enrichStreamLifts
	// (lift_enrich.go) so an in-progress enrichment of the same activity
	// blocks heuristic inserts and vice versa. See liftAdvisoryLockNs.
	//
	// Retry loop (Option A): pg_try_advisory_lock with bounded retries up
	// to ~100 ms total. The lock is held only for the duration of one
	// INSERT, so contention windows are sub-ms in practice. If retries
	// exhaust, return (false, nil): another worker is currently producing
	// a row for this activity; the caller's batch will see that row on
	// the next retry path or via the ON CONFLICT branch when the worker
	// commits. We deliberately do NOT return an error — exhausting retries
	// is a "skipped this insert because something else is doing it" signal,
	// not a failure.
	lockConn, err := db.Pool.Acquire(ctx)
	if err != nil {
		return false, fmt.Errorf("insert heuristic candidate: acquire conn for advisory lock: %w", err)
	}
	defer lockConn.Release()
	lockKey := liftAdvisoryLockKey(activityID)

	const (
		maxRetries   = 10
		retryBackoff = 10 * time.Millisecond // 10 retries × 10 ms ≈ 100 ms total
	)
	var locked bool
	for range maxRetries {
		if err := lockConn.QueryRow(ctx, "SELECT pg_try_advisory_lock($1)", lockKey).Scan(&locked); err != nil {
			return false, fmt.Errorf("insert heuristic candidate: try advisory lock: %w", err)
		}
		if locked {
			break
		}
		// Sleep with ctx cancellation: aborting the request must propagate.
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(retryBackoff):
		}
	}
	if !locked {
		slog.Info("InsertHeuristicCandidateIfNotRejected: another worker holds the lift advisory lock, skipping",
			"activity_id", activityID,
			"max_retries", maxRetries,
			"backoff", retryBackoff)
		return false, nil
	}
	defer func() {
		// Unlock with a fresh background context so cancellation does not
		// leak the lock. Mirrors the pattern in enrichStreamLifts.
		releaseCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, unlockErr := lockConn.Exec(releaseCtx, "SELECT pg_advisory_unlock($1)", lockKey); unlockErr != nil {
			slog.Warn("InsertHeuristicCandidateIfNotRejected: advisory unlock failed",
				"activity_id", activityID,
				"error", unlockErr)
		}
	}()

	// Single atomic statement: insert only when no rejected row with boundaries
	// within ±5 s exists. The interval literals avoid pgx type-inference issues
	// with make_interval(secs => $N) that appeared in soft-reject.
	//
	// Run on the same lockConn so the INSERT is serialized behind the lock
	// acquisition on this connection (otherwise the lock and the INSERT could
	// race against the connection-pool scheduler).
	tag, err := lockConn.Exec(ctx, `
		INSERT INTO activity_lift_candidates
			(activity_id, started_at, ended_at, duration_s, ascent_m, descent_m, distance_m,
			 confidence, confirmed, source)
		SELECT $1, $2, $3, $4, $5, $6, $7, $8, false, 'heuristic'
		WHERE EXISTS (SELECT 1 FROM activities a WHERE a.id = $1 AND a.user_id = $9)
		  AND NOT EXISTS (
			SELECT 1 FROM activity_lift_candidates rej
			WHERE rej.activity_id = $1
			  AND rej.rejected_by_user = true
			  AND ABS(EXTRACT(EPOCH FROM (rej.started_at - $2::timestamptz))) <= 5
			  AND ABS(EXTRACT(EPOCH FROM (rej.ended_at   - $3::timestamptz))) <= 5
		  )
		ON CONFLICT (activity_id, started_at) DO NOTHING
	`, activityID, in.StartedAt, in.EndedAt, in.DurationS,
		in.AscentM, in.DescentM, in.DistanceM, in.Confidence, userID)
	if err != nil {
		return false, fmt.Errorf("insert heuristic candidate: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}

// IsOSMRejectedInWindow reports whether a soft-rejected audit-row scoped
// to source='osm' covers the given [startedAt, endedAt] window with both
// per-boundary deltas ≤ 5 s. The OSM-snap pipeline calls this as an early
// exit before doing the relatively expensive segment_effort INSERT, so a
// previously rejected OSM row short-circuits the snap path.
//
// The boundary-delta tolerance mirrors InsertHeuristicCandidateIfNotRejected
// (Slot-2 F4): a re-detection that has shifted by more than 5 s on either
// edge is treated as a distinct lift and is not suppressed.
//
// Source-scoped helper, NOT the symmetric contract: this function only
// reports source='osm' rejected rows. The full symmetric "any rejected row
// blocks any future detection in window" contract is enforced inside
// insertAuditCandidate (lift_enrich.go) via IsRejectedAnySourceInWindow —
// see the comment block above InsertHeuristicCandidateIfNotRejected for
// the rationale and the user-decision anchor.
func (db *DB) IsOSMRejectedInWindow(ctx context.Context, activityID string, startedAt, endedAt time.Time) (bool, error) {
	var exists bool
	err := db.Pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM activity_lift_candidates
			WHERE activity_id = $1
			  AND source = 'osm'
			  AND rejected_by_user = true
			  AND ABS(EXTRACT(EPOCH FROM (started_at - $2::timestamptz))) <= 5
			  AND ABS(EXTRACT(EPOCH FROM (ended_at   - $3::timestamptz))) <= 5
		)`, activityID, startedAt, endedAt).Scan(&exists)
	if err != nil {
		return false, fmt.Errorf("check rejected OSM window: %w", err)
	}
	return exists, nil
}

// IsRejectedAnySourceInWindow reports whether ANY soft-rejected audit-row
// (regardless of source) covers the given [startedAt, endedAt] window with
// both per-boundary deltas ≤ 5 s. Used by insertAuditCandidate to enforce
// the symmetric reject contract: once a user soft-rejects a candidate at a
// window, no future detection — heuristic or OSM — re-creates it.
//
// Why a separate helper from IsOSMRejectedInWindow: the OSM-snap pipeline
// uses IsOSMRejectedInWindow as a cheap early-exit (skip the segment_effort
// INSERT when an OSM-rejected row already exists). The full symmetric check
// also covers heuristic-rejected rows, but is only consulted at the audit-row
// insert site where the ON CONFLICT (activity_id, started_at) DO UPDATE
// would otherwise silently flip a rejected heuristic row's source to 'osm'
// and re-introduce the F14 poisoning bug.
func (db *DB) IsRejectedAnySourceInWindow(ctx context.Context, activityID string, startedAt, endedAt time.Time) (bool, error) {
	var exists bool
	err := db.Pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM activity_lift_candidates
			WHERE activity_id = $1
			  AND rejected_by_user = true
			  AND ABS(EXTRACT(EPOCH FROM (started_at - $2::timestamptz))) <= 5
			  AND ABS(EXTRACT(EPOCH FROM (ended_at   - $3::timestamptz))) <= 5
		)`, activityID, startedAt, endedAt).Scan(&exists)
	if err != nil {
		return false, fmt.Errorf("check rejected window (any source): %w", err)
	}
	return exists, nil
}

// ResetSoftRejectedLiftCandidates clears the rejected_by_user flag on every
// lift candidate that belongs to the authenticated user. Returns the number of
// rows cleared and the number of distinct activities affected. Multi-tenant:
// the JOIN ensures only rows owned by userID are touched.
func (db *DB) ResetSoftRejectedLiftCandidates(ctx context.Context, userID string) (cleared int, activities int, err error) {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return 0, 0, fmt.Errorf("reset soft-rejected lift candidates: begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	var affectedActivityIDs []string
	row := tx.QueryRow(ctx, `
		WITH updated AS (
			UPDATE activity_lift_candidates alc
			SET    rejected_by_user = false
			FROM   activities a
			WHERE  alc.activity_id = a.id
			  AND  a.user_id       = $1
			  AND  alc.rejected_by_user = true
			RETURNING alc.activity_id
		)
		SELECT COUNT(*) AS cleared,
		       COUNT(DISTINCT activity_id) AS activities,
		       COALESCE(array_agg(DISTINCT activity_id::text), ARRAY[]::text[]) AS activity_ids
		FROM   updated
	`, userID)
	if err := row.Scan(&cleared, &activities, &affectedActivityIDs); err != nil {
		return 0, 0, fmt.Errorf("reset soft-rejected lift candidates: %w", err)
	}

	gearByActivity := make(map[string][]string, len(affectedActivityIDs))
	for _, activityID := range affectedActivityIDs {
		gearIDs, err := db.recomputeLiftStatsTx(ctx, tx, userID, activityID)
		if err != nil {
			return 0, 0, fmt.Errorf("reset soft-rejected lift candidates: recompute %s: %w", activityID, err)
		}
		gearByActivity[activityID] = gearIDs
	}
	// Lifts are check inputs of the governed totals; a reset can touch
	// many activities (bulk).
	if _, err := enqueueValueRecheckIDsTx(ctx, tx, affectedActivityIDs, true); err != nil {
		return 0, 0, fmt.Errorf("reset soft-rejected lift candidates: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return 0, 0, fmt.Errorf("reset soft-rejected lift candidates: commit: %w", err)
	}
	for _, activityID := range affectedActivityIDs {
		db.afterLiftStatsCommit(ctx, userID, activityID, gearByActivity[activityID])
	}
	if len(affectedActivityIDs) > 0 {
		db.StartQueuedRecompute(ctx, userID)
	}
	return cleared, activities, nil
}

// ConfirmAllLiftCandidates bulk-confirms every unconfirmed, non-rejected
// lift candidate of the given activity, sets activities.lifts_acknowledged_at
// to NOW(), and recomputes activities.lift_* aggregates atomically in one Tx.
//
// Idempotent: a second call against an already-confirmed corpus updates 0
// candidate rows but still refreshes lifts_acknowledged_at to NOW() (the
// "user re-acknowledged" signal). The recompute is also idempotent.
//
// lift review workflow
func (db *DB) ConfirmAllLiftCandidates(ctx context.Context, userID, activityID string) error {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("confirm-all lift candidates: begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // Rollback after Commit is a no-op

	// Owner check + acknowledged_at write in one statement. RETURNING the
	// id ensures a 0-row UPDATE (wrong owner / wrong activity) propagates as
	// pgx.ErrNoRows and the handler maps it to 404.
	var ownedID string
	if err := tx.QueryRow(ctx, `
		UPDATE activities
		SET    lifts_acknowledged_at = NOW()
		WHERE  id = $1 AND user_id = $2
		RETURNING id
	`, activityID, userID).Scan(&ownedID); err != nil {
		return err
	}

	if _, err := tx.Exec(ctx, `
		UPDATE activity_lift_candidates
		SET    confirmed = true
		WHERE  activity_id = $1
		  AND  confirmed = false
		  AND  NOT rejected_by_user
	`, activityID); err != nil {
		return fmt.Errorf("confirm-all lift candidates: update candidates: %w", err)
	}

	gearIDs, err := db.recomputeLiftStatsTx(ctx, tx, userID, activityID)
	if err != nil {
		return err
	}
	// Lifts are check inputs of the governed totals.
	if _, err := enqueueValueRecheckIDsTx(ctx, tx, []string{activityID}, false); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("confirm-all lift candidates: commit: %w", err)
	}
	db.afterLiftStatsCommit(ctx, userID, activityID, gearIDs)
	db.StartQueuedRecompute(ctx, userID)
	return nil
}

// RejectAllLiftCandidates bulk-soft-rejects every unconfirmed, non-rejected
// lift candidate of the given activity, sets lifts_acknowledged_at to
// NOW(), and recomputes lift_* aggregates atomically in one Tx.
//
// Idempotent and atomic — same contract as ConfirmAllLiftCandidates.
//
// lift review workflow
func (db *DB) RejectAllLiftCandidates(ctx context.Context, userID, activityID string) error {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("reject-all lift candidates: begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	var ownedID string
	if err := tx.QueryRow(ctx, `
		UPDATE activities
		SET    lifts_acknowledged_at = NOW()
		WHERE  id = $1 AND user_id = $2
		RETURNING id
	`, activityID, userID).Scan(&ownedID); err != nil {
		return err
	}

	if _, err := tx.Exec(ctx, `
		UPDATE activity_lift_candidates
		SET    rejected_by_user = true
		WHERE  activity_id = $1
		  AND  confirmed = false
		  AND  NOT rejected_by_user
	`, activityID); err != nil {
		return fmt.Errorf("reject-all lift candidates: update candidates: %w", err)
	}

	gearIDs, err := db.recomputeLiftStatsTx(ctx, tx, userID, activityID)
	if err != nil {
		return err
	}
	// Lifts are check inputs of the governed totals.
	if _, err := enqueueValueRecheckIDsTx(ctx, tx, []string{activityID}, false); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("reject-all lift candidates: commit: %w", err)
	}
	db.afterLiftStatsCommit(ctx, userID, activityID, gearIDs)
	db.StartQueuedRecompute(ctx, userID)
	return nil
}

// AcknowledgeLifts sets activities.lifts_acknowledged_at = NOW() without
// touching candidates. The X-close path of the review modal calls this so
// the modal does not auto-trigger again (User-Quote 2026-05-08 #6).
//
// 0-row UPDATE (wrong owner) → pgx.ErrNoRows → 404 in the handler.
//
// lift review workflow
func (db *DB) AcknowledgeLifts(ctx context.Context, userID, activityID string) error {
	var ownedID string
	if err := db.Pool.QueryRow(ctx, `
		UPDATE activities
		SET    lifts_acknowledged_at = NOW()
		WHERE  id = $1 AND user_id = $2
		RETURNING id
	`, activityID, userID).Scan(&ownedID); err != nil {
		return err
	}
	return nil
}

// RecalculateActivityLifts performs a hard-reset of one activity's lift
// detection state (User-Quote 2026-05-08 #5):
//
//   - DELETE all activity_lift_candidates rows of the activity (including
//     soft-rejected ones — the user is opting back in to a clean slate).
//   - DELETE all coupled lift segment_efforts rows (segment_type='lift')
//     for the activity. There is no DB-level FK from
//     activity_lift_candidates.segment_effort_id to segment_efforts (the
//     hypertable's composite PK is not referenceable; see migration 000357
//     comment), so the DELETE is explicit.
//   - SET activities.lifts_acknowledged_at = NULL.
//
// The transaction commits these mutations atomically. Re-enrichment is
// triggered AFTER commit by the caller (handler) — running it inside the
// Tx would introduce a deadlock risk against the lift advisory lock used
// by enrichStreamLifts.
//
// Owner check is enforced via the activities UPDATE (RETURNING id);
// 0-row UPDATE → pgx.ErrNoRows → handler maps to 404.
//
// lift review workflow
func (db *DB) RecalculateActivityLifts(ctx context.Context, userID, activityID string) error {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("recalculate activity lifts: begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	// Owner check + acknowledged_at clear in one statement.
	var ownedID string
	if err := tx.QueryRow(ctx, `
		UPDATE activities
		SET    lifts_acknowledged_at = NULL,
		       lift_count = 0, lift_distance_m = 0,
		       lift_ascent_m = 0, lift_descent_m = 0, lift_duration_s = 0
		WHERE  id = $1 AND user_id = $2
		RETURNING id
	`, activityID, userID).Scan(&ownedID); err != nil {
		return err
	}

	// Hard-DELETE all candidates (including rejected ones — explicit reset).
	if _, err := tx.Exec(ctx, `
		DELETE FROM activity_lift_candidates
		WHERE activity_id = $1
	`, activityID); err != nil {
		return fmt.Errorf("recalculate activity lifts: delete candidates: %w", err)
	}

	// Hard-DELETE coupled lift segment_efforts. Mirrors the join shape used
	// in enrichStreamLifts (lift_enrich.go) so re-enrichment runs against
	// an empty slate.
	if _, err := tx.Exec(ctx, `
		DELETE FROM segment_efforts se
		USING segments s
		WHERE se.activity_id = $1
		  AND s.id = se.segment_id
		  AND s.segment_type = 'lift'
	`, activityID); err != nil {
		return fmt.Errorf("recalculate activity lifts: delete lift segment_efforts: %w", err)
	}

	gearIDs, err := db.refreshActivityGearStatsTx(ctx, tx, userID, activityID)
	if err != nil {
		return fmt.Errorf("recalculate activity lifts: refresh gear stats: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("recalculate activity lifts: commit: %w", err)
	}
	db.afterLiftStatsCommit(ctx, userID, activityID, gearIDs)
	return nil
}
