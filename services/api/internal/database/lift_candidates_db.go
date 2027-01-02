package database

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/editor"
)

// DeleteActivityLiftCandidates removes all lift candidates for an activity (Stage 2 data).
func (db *DB) DeleteActivityLiftCandidates(ctx context.Context, activityID string) error {
	_, err := db.Pool.Exec(ctx, `DELETE FROM activity_lift_candidates WHERE activity_id = $1`, activityID)
	return err
}

// LiftCandidate represents an unconfirmed lift ride detected by ML.
//
// OsmName / OsmAerialway are optional for either source. They are populated
// only through a visible, same-account segment effort and segment. Missing
// or detached references retain the candidate with no labels. The frontend
// filters a whitelist of known aerialway values; raw
// values are forwarded as-is so the whitelist can evolve without a backend
// release.
type LiftCandidate struct {
	ID              string    `json:"id"`
	ActivityID      string    `json:"activity_id"`
	StartedAt       time.Time `json:"started_at"`
	EndedAt         time.Time `json:"ended_at"`
	DurationS       int       `json:"duration_s"`
	AscentM         float64   `json:"ascent_m"`
	DescentM        *float64  `json:"descent_m,omitempty"`
	DistanceM       *float64  `json:"distance_m,omitempty"`
	Confidence      string    `json:"confidence"`
	Confirmed       bool      `json:"confirmed"`
	RejectedByUser  bool      `json:"rejected_by_user"`
	Source          string    `json:"source"`
	SegmentEffortID *string   `json:"segment_effort_id"`
	OsmName         *string   `json:"osm_name,omitempty"`
	OsmAerialway    *string   `json:"osm_aerialway,omitempty"`
}

type LiftCandidateFilter struct {
	Source          string
	IncludeRejected bool
}

func (db *DB) GetLiftCandidates(ctx context.Context, activityID, userID string, filter LiftCandidateFilter) ([]LiftCandidate, error) {
	var result []LiftCandidate
	err := db.withRequestTxOptions(ctx, userID, requestReadSnapshot, activityID, readOwnedActivity(ctx, activityID, func(tx pgx.Tx) error {
		var err error
		result, err = getLiftCandidates(ctx, tx, activityID, filter)
		return err
	}))
	if err != nil {
		return nil, err
	}
	return result, nil
}

func getLiftCandidates(ctx context.Context, tx pgx.Tx, activityID string, filter LiftCandidateFilter) ([]LiftCandidate, error) {
	// Labels are optional and never decide whether a visible candidate exists.
	query := `
		SELECT
			alc.id::text,
			alc.activity_id::text,
			alc.started_at,
			alc.ended_at,
			alc.duration_s,
			alc.ascent_m,
			alc.descent_m,
			alc.distance_m,
			alc.confidence,
			alc.confirmed,
			alc.rejected_by_user,
			alc.source,
			alc.segment_effort_id::text,
			label.osm_name,
			label.osm_aerialway
		FROM activity_lift_candidates alc
		LEFT JOIN skadia_activity_lift_labels AS label ON label.candidate_id = alc.id
		WHERE alc.activity_id = $1
	`
	args := []any{activityID}
	if filter.Source != "" {
		args = append(args, filter.Source)
		query += fmt.Sprintf(" AND alc.source = $%d", len(args))
	}
	if !filter.IncludeRejected {
		query += " AND NOT alc.rejected_by_user"
	}
	query += " ORDER BY alc.started_at"

	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]LiftCandidate, 0)
	for rows.Next() {
		var c LiftCandidate
		if err := rows.Scan(&c.ID, &c.ActivityID, &c.StartedAt, &c.EndedAt,
			&c.DurationS, &c.AscentM, &c.DescentM, &c.DistanceM, &c.Confidence,
			&c.Confirmed, &c.RejectedByUser, &c.Source, &c.SegmentEffortID,
			&c.OsmName, &c.OsmAerialway); err != nil {
			return nil, err
		}
		result = append(result, c)
	}
	return result, rows.Err()
}

// ErrLiftDetectionRunning refuses a decision about lifts that a detection the
// user has asked for is about to discard.
var ErrLiftDetectionRunning = errors.New("the lifts of the activity are being detected again")

// refuseDuringLiftDetectionTx returns ErrLiftDetectionRunning while such a
// detection of the activity runs. The caller has locked the activity. The
// detection takes the same lock before it discards the decisions, and its job
// exists before that, so no decision gets lost in between.
func refuseDuringLiftDetectionTx(ctx context.Context, tx pgx.Tx, userID, activityID string) error {
	running, _, err := runningLiftRecomputeJob(ctx, tx, userID, activityID)
	if err != nil {
		return fmt.Errorf("check for a running lift detection: %w", err)
	}
	if running {
		return ErrLiftDetectionRunning
	}
	return nil
}

// lockActivityOfLiftTx locks the activity of a lift candidate of the user for a
// decision about the lift. It returns pgx.ErrNoRows without such a candidate and
// ErrLiftDetectionRunning if the decision would be discarded. Every change of
// lifts locks in the same order, so that two of them cannot block each other: the
// activity, the efforts (LockImportedLiftEffortsTx) where it replaces them, then
// the candidates.
func lockActivityOfLiftTx(ctx context.Context, tx pgx.Tx, userID, candidateID string) error {
	var activityID string
	if err := tx.QueryRow(ctx, `
		SELECT a.id::text FROM activities a
		WHERE a.id = (SELECT activity_id FROM activity_lift_candidates WHERE id = $1) AND a.user_id = $2
		FOR NO KEY UPDATE`, candidateID, userID).Scan(&activityID); err != nil {
		return err
	}
	return refuseDuringLiftDetectionTx(ctx, tx, userID, activityID)
}

// ConfirmLiftCandidate flips a candidate's confirmed flag and recomputes the
// owning activity's lift_* aggregates atomically.
//
// The candidate UPDATE
// and the recompute now share a single transaction. Previously the UPDATE
// committed via auto-commit and recomputeLiftStats opened its own Tx; if
// recompute failed (DB hiccup, gear-stats failure, etc.) the candidate
// stayed flipped while activities.lift_* and gear stats remained stale and
// the user could only recover via a global /lifts/recalculate-all.
func (db *DB) ConfirmLiftCandidate(ctx context.Context, userID, candidateID, activityID string) error {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("confirm lift candidate: begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // Rollback after Commit is a no-op

	if err := lockActivityOfLiftTx(ctx, tx, userID, candidateID); err != nil {
		return err
	}
	var returnedActivityID string
	if err := tx.QueryRow(ctx,
		`UPDATE activity_lift_candidates alc
		 SET confirmed = true
		 FROM activities a
		 WHERE alc.id = $1 AND alc.activity_id = $2
		   AND a.id = alc.activity_id AND a.user_id = $3
		 RETURNING alc.activity_id`,
		candidateID, activityID, userID,
	).Scan(&returnedActivityID); err != nil {
		return err
	}
	gearIDs, _, err := db.recomputeLiftStatsTx(ctx, tx, userID, returnedActivityID)
	if err != nil {
		return err
	}
	// Lifts are check inputs of the governed totals.
	if _, err := enqueueValueRecheckIDsTx(ctx, tx, []string{returnedActivityID}, false); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("confirm lift candidate: commit: %w", err)
	}
	db.afterLiftStatsCommit(ctx, userID, returnedActivityID, gearIDs)
	db.StartQueuedRecompute(ctx, userID)
	return nil
}

// RejectLiftCandidate soft-rejects a lift candidate and recomputes activity
// lift stats. The row is marked rejected_by_user=true rather than deleted so
// that it survives subsequent re-enrichment passes (soft-reject: the idempotent
// DELETE in enrichStreamLifts now skips rows with rejected_by_user=true).
//
// The candidate UPDATE
// and the recompute share a single transaction so that a recompute failure
// rolls back the soft-reject too — see ConfirmLiftCandidate for the full
// rationale.
func (db *DB) RejectLiftCandidate(ctx context.Context, userID, candidateID, activityID string) error {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("reject lift candidate: begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // Rollback after Commit is a no-op

	if err := lockActivityOfLiftTx(ctx, tx, userID, candidateID); err != nil {
		return err
	}
	var returnedActivityID string
	if err := tx.QueryRow(ctx,
		`UPDATE activity_lift_candidates alc
		 SET rejected_by_user = true
		 FROM activities a
		 WHERE alc.id = $1 AND alc.activity_id = $2
		   AND a.id = alc.activity_id AND a.user_id = $3
		 RETURNING alc.activity_id`,
		candidateID, activityID, userID,
	).Scan(&returnedActivityID); err != nil {
		return err
	}
	gearIDs, _, err := db.recomputeLiftStatsTx(ctx, tx, userID, returnedActivityID)
	if err != nil {
		return err
	}
	// Lifts are check inputs of the governed totals.
	if _, err := enqueueValueRecheckIDsTx(ctx, tx, []string{returnedActivityID}, false); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("reject lift candidate: commit: %w", err)
	}
	db.afterLiftStatsCommit(ctx, userID, returnedActivityID, gearIDs)
	db.StartQueuedRecompute(ctx, userID)
	return nil
}

// UnconfirmLiftCandidate flips a previously-confirmed lift candidate's
// confirmed flag back to false and recomputes the activity's lift_*
// aggregates. Mirrors ConfirmLiftCandidate's atomicity contract: the
// candidate UPDATE and the recompute share a single transaction.
//
// Restrictions:
//   - rejected_by_user = false (a soft-rejected row already implies the
//     user wants it OUT of aggregates; unconfirming it would be confusing).
//
// The clause is enforced in the WHERE, so a 0-row UPDATE propagates
// pgx.ErrNoRows, which the handler maps to 404.
func (db *DB) UnconfirmLiftCandidate(ctx context.Context, userID, candidateID, activityID string) error {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("unconfirm lift candidate: begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // Rollback after Commit is a no-op

	if err := lockActivityOfLiftTx(ctx, tx, userID, candidateID); err != nil {
		return err
	}
	var returnedActivityID string
	if err := tx.QueryRow(ctx,
		`UPDATE activity_lift_candidates alc
		 SET confirmed = false
		 FROM activities a
		 WHERE alc.id = $1 AND alc.activity_id = $2
		   AND a.id = alc.activity_id AND a.user_id = $3
		   AND NOT alc.rejected_by_user
		 RETURNING alc.activity_id`,
		candidateID, activityID, userID,
	).Scan(&returnedActivityID); err != nil {
		return err
	}
	gearIDs, _, err := db.recomputeLiftStatsTx(ctx, tx, userID, returnedActivityID)
	if err != nil {
		return err
	}
	// Lifts are check inputs of the governed totals.
	if _, err := enqueueValueRecheckIDsTx(ctx, tx, []string{returnedActivityID}, false); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("unconfirm lift candidate: commit: %w", err)
	}
	db.afterLiftStatsCommit(ctx, userID, returnedActivityID, gearIDs)
	db.StartQueuedRecompute(ctx, userID)
	return nil
}

// RestoreLiftCandidate clears the soft-reject flag on a single candidate
// owned (transitively via activities.user_id) by userID. The candidate's
// restored candidates are returned to the review queue with confirmed=false.
//
// The owner check uses a JOIN to activities so a wrong-owner candidateID
// produces a 0-row UPDATE → pgx.ErrNoRows → 404. The same WHERE clause
// also enforces that there is something to restore: the lift is rejected, or
// it lacks its ride from map data, because storing that failed or was not
// possible before. Otherwise it returns 404 so the frontend can surface a
// stale-state error.
//
// Returns the activity_id of the restored candidate so the handler can
// recompute aggregates and re-fire rules. lostEffort says that the ride of the
// lift from map data was removed while it was rejected: it does not count, also
// not after a confirmation, until the detection has stored the ride again.
//
// lift review workflow
func (db *DB) RestoreLiftCandidate(ctx context.Context, userID, candidateID string) (activityID string, lostEffort bool, err error) {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return "", false, fmt.Errorf("restore lift candidate: begin tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	if err := lockActivityOfLiftTx(ctx, tx, userID, candidateID); err != nil {
		return "", false, err
	}
	// The WHERE clause enforces the owner and that something is to be restored;
	// either failure surfaces as ErrNoRows.
	if err := tx.QueryRow(ctx, `
		UPDATE activity_lift_candidates alc
		SET    confirmed = alc.confirmed AND NOT alc.rejected_by_user,
		       rejected_by_user = false
		FROM   activities a
		WHERE  alc.id = $1
		  AND  a.id = alc.activity_id
		  AND  a.user_id = $2
		  AND  (alc.rejected_by_user OR alc.source = 'osm' AND alc.segment_effort_id IS NULL)
		RETURNING alc.activity_id, alc.source = 'osm' AND alc.segment_effort_id IS NULL
	`, candidateID, userID).Scan(&activityID, &lostEffort); err != nil {
		return "", false, err
	}

	gearIDs, _, err := db.recomputeLiftStatsTx(ctx, tx, userID, activityID)
	if err != nil {
		return "", false, err
	}
	// Lifts are check inputs of the governed totals.
	if _, err := enqueueValueRecheckIDsTx(ctx, tx, []string{activityID}, false); err != nil {
		return "", false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return "", false, fmt.Errorf("restore lift candidate: commit: %w", err)
	}
	db.afterLiftStatsCommit(ctx, userID, activityID, gearIDs)
	db.StartQueuedRecompute(ctx, userID)
	return activityID, lostEffort, nil
}

// CopyLiftDecisionsTx gives the second part of a split the lifts of activityID
// inside window that the user confirmed or rejected. Lift detection on the part
// then keeps the decisions.
func CopyLiftDecisionsTx(ctx context.Context, tx pgx.Tx, activityID, partID string, window editor.Window) error {
	if _, err := tx.Exec(ctx, `
		INSERT INTO activity_lift_candidates (activity_id, started_at, ended_at, duration_s,
			ascent_m, descent_m, distance_m, confidence, confirmed, source, rejected_by_user)
		SELECT $2, started_at, ended_at, duration_s,
			ascent_m, descent_m, distance_m, confidence, confirmed, source, rejected_by_user
		FROM activity_lift_candidates
		WHERE activity_id = $1 AND (confirmed OR rejected_by_user)
		  AND COALESCE(started_at >= $3::timestamptz, true) AND COALESCE(ended_at <= $4::timestamptz, true)`,
		activityID, partID, window.From, window.To); err != nil {
		return fmt.Errorf("copy lift decisions: %w", err)
	}
	return nil
}
