package database

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
)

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
