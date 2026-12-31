package database

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"
)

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

	// The activities first, as in lockActivityOfLiftTx.
	rows, err := tx.Query(ctx, `
		SELECT a.id::text FROM activities a
		WHERE a.user_id = $1 AND EXISTS (
			SELECT 1 FROM activity_lift_candidates alc WHERE alc.activity_id = a.id AND alc.rejected_by_user)
		ORDER BY a.id
		FOR NO KEY UPDATE`, userID)
	if err != nil {
		return 0, 0, fmt.Errorf("reset soft-rejected lift candidates: lock activities: %w", err)
	}
	locked, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return 0, 0, fmt.Errorf("reset soft-rejected lift candidates: lock activities: %w", err)
	}

	var affectedActivityIDs []string
	row := tx.QueryRow(ctx, `
		WITH updated AS (
			UPDATE activity_lift_candidates alc
			SET    rejected_by_user = false
			FROM   activities a
			WHERE  alc.activity_id = a.id
			  AND  a.user_id       = $1
			  AND  alc.activity_id = ANY($2::uuid[])
			  AND  alc.rejected_by_user = true
			RETURNING alc.activity_id
		)
		SELECT COUNT(*) AS cleared,
		       COUNT(DISTINCT activity_id) AS activities,
		       COALESCE(array_agg(DISTINCT activity_id::text), ARRAY[]::text[]) AS activity_ids
		FROM   updated
	`, userID, locked)
	if err := row.Scan(&cleared, &activities, &affectedActivityIDs); err != nil {
		return 0, 0, fmt.Errorf("reset soft-rejected lift candidates: %w", err)
	}

	gearByActivity := make(map[string][]string, len(affectedActivityIDs))
	for _, activityID := range affectedActivityIDs {
		gearIDs, _, err := db.recomputeLiftStatsTx(ctx, tx, userID, activityID, WithBulk())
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
	if err := refuseDuringLiftDetectionTx(ctx, tx, userID, activityID); err != nil {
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

	gearIDs, _, err := db.recomputeLiftStatsTx(ctx, tx, userID, activityID)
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
	if err := refuseDuringLiftDetectionTx(ctx, tx, userID, activityID); err != nil {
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

	gearIDs, _, err := db.recomputeLiftStatsTx(ctx, tx, userID, activityID)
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
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("acknowledge lifts: begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // Rollback after Commit is a no-op
	var ownedID string
	if err := tx.QueryRow(ctx, `
		UPDATE activities
		SET    lifts_acknowledged_at = NOW()
		WHERE  id = $1 AND user_id = $2
		RETURNING id
	`, activityID, userID).Scan(&ownedID); err != nil {
		return err
	}
	// The user has not seen the lifts that the running detection stores.
	if err := refuseDuringLiftDetectionTx(ctx, tx, userID, activityID); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("acknowledge lifts: commit: %w", err)
	}
	return nil
}

// RecalculateActivityLifts performs a hard-reset of one activity's lift
// detection state (User-Quote 2026-05-08 #5):
//
//   - DELETE all activity_lift_candidates rows of the activity (including
//     soft-rejected ones — the user is opting back in to a clean slate).
//   - DELETE all segment_efforts rows of the activity on lifts imported from
//     map data; efforts on lifts a user drew belong to ordinary matching.
//     There is no DB-level FK from activity_lift_candidates.segment_effort_id
//     to segment_efforts (the hypertable's composite PK is not referenceable;
//     see migration 000357 comment), so the DELETE is explicit.
//   - SET activities.lifts_acknowledged_at = NULL.
//
// The transaction commits these mutations atomically. It is for an activity
// whose detection the user has switched off. To detect the lifts again, the
// detection discards them itself, together with storing the new ones
// (enrichment.StreamEnrichmentSettings.DiscardLiftDecisions).
//
// Owner check is enforced via the activities UPDATE (RETURNING);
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
		SET    lifts_acknowledged_at = NULL
		WHERE  id = $1 AND user_id = $2
		RETURNING id
	`, activityID, userID).Scan(&ownedID); err != nil {
		return err
	}

	// After the activity row, like the writers of tracks, and before the
	// candidates and efforts, like the lift detection.
	liftIDs, err := LockImportedLiftEffortsTx(ctx, tx, activityID, userID)
	if err != nil {
		return fmt.Errorf("recalculate activity lifts: %w", err)
	}

	// Hard-DELETE all candidates (including rejected ones — explicit reset).
	if _, err := tx.Exec(ctx, `
		DELETE FROM activity_lift_candidates
		WHERE activity_id = $1
	`, activityID); err != nil {
		return fmt.Errorf("recalculate activity lifts: delete candidates: %w", err)
	}

	// Hard-DELETE coupled lift segment_efforts. Mirrors the join shape used
	// in enrichStreamLifts (lift_enrich.go).
	if _, err := tx.Exec(ctx, `
		DELETE FROM segment_efforts se
		USING segments s
		WHERE se.activity_id = $1
		  AND s.id = se.segment_id
		  AND `+ImportedLiftSQL("s")+`
	`, activityID); err != nil {
		return fmt.Errorf("recalculate activity lifts: delete lift segment_efforts: %w", err)
	}

	// Without rides the totals become zero.
	gearIDs, queued, err := db.recomputeLiftStatsTx(ctx, tx, userID, activityID)
	if err != nil {
		return fmt.Errorf("recalculate activity lifts: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("recalculate activity lifts: commit: %w", err)
	}
	db.afterLiftStatsCommit(ctx, userID, activityID, gearIDs)
	if queued {
		db.StartQueuedRecompute(ctx, userID)
	}
	if err := db.SegmentEffortsChanged(ctx, nil, liftIDs...); err != nil {
		slog.Warn("recalculate activity lifts: refresh of the segments failed", "activity_id", activityID, "error", err)
	}
	return nil
}
