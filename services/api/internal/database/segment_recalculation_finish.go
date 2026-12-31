package database

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// A run whose activities are all processed is not finished yet: the counts and
// observations of its segment follow. The worker that ended the last activity
// claims the run for that. Any other worker takes over once the claim is older
// than segmentRecalculationFinishLease, which also covers runs that lost their
// last activities because those were deleted.
const (
	// SegmentRecalculationFinishTimeout is how long the refresh of the segment
	// may take. It goes on for segmentRefreshGrace after that, so the claim lasts
	// longer.
	SegmentRecalculationFinishTimeout = 5 * time.Minute
	segmentRecalculationFinishLease   = SegmentRecalculationFinishTimeout + 2*time.Minute
	// segmentRecalculationGiveUpAfter is the time after the last activity from
	// which a run that cannot be finished ends as failed.
	segmentRecalculationGiveUpAfter = 15 * time.Minute
)

// openSegmentRecalculationSQL tells whether the run has activities left.
func openSegmentRecalculationSQL(runExpr string) string {
	return `EXISTS (
		SELECT 1
		FROM segment_recalculation_run_activities
		WHERE run_id = ` + runExpr + `
		  AND status IN ('queued', 'running')
	)`
}

// SegmentRecalculationFinish is a claimed run that only has to be finished.
type SegmentRecalculationFinish struct {
	RunID     string
	SegmentID string
	// GiveUp says that the run ends as failed if it cannot be finished now.
	GiveUp bool
}

// ClaimProcessedSegmentRecalculation claims the run for finishing if this worker
// has ended its last activity.
func (db *DB) ClaimProcessedSegmentRecalculation(ctx context.Context, runID, workerID string) (*SegmentRecalculationFinish, error) {
	return scanSegmentRecalculationFinish(db.Pool.QueryRow(ctx, `
		UPDATE segment_recalculation_runs r
		SET claimed_at = NOW()
		WHERE id = $1
		  AND status IN ('queued', 'running')
		  AND claimed_by = $2
		  AND NOT `+openSegmentRecalculationSQL("r.id")+`
		RETURNING id, segment_id, false`, runID, workerID))
}

// ClaimEmptySegmentRecalculation claims a run that was created without
// activities, once no run before it has a free one.
func (db *DB) ClaimEmptySegmentRecalculation(ctx context.Context, workerID string) (*SegmentRecalculationFinish, error) {
	return scanSegmentRecalculationFinish(db.Pool.QueryRow(ctx, `
		UPDATE segment_recalculation_runs
		SET status = 'running',
		    started_at = NOW(),
		    claimed_at = NOW(),
		    claimed_by = $1
		WHERE id = (
			SELECT id
			FROM segment_recalculation_runs waiting
			WHERE status = 'queued'
			  AND total_activities = 0
			  AND NOT `+openSegmentRecalculationSQL("waiting.id")+`
			  AND NOT EXISTS (
				SELECT 1
				FROM segment_recalculation_runs earlier
				WHERE earlier.status IN ('queued', 'running')
				  AND (`+segmentRunTurnSQL("earlier")+`) < (`+segmentRunTurnSQL("waiting")+`)
				  AND EXISTS (
					SELECT 1
					FROM segment_recalculation_run_activities
					WHERE run_id = earlier.id
					  AND `+freeSegmentRecalculationActivitySQL+`
				  )
			  )
			ORDER BY created_at
			LIMIT 1
			FOR NO KEY UPDATE SKIP LOCKED
		)
		RETURNING id, segment_id, false`, workerID))
}

// ClaimAbandonedSegmentRecalculation claims an unfinished run without open
// activities that no worker is finishing.
func (db *DB) ClaimAbandonedSegmentRecalculation(ctx context.Context, workerID string) (*SegmentRecalculationFinish, error) {
	return scanSegmentRecalculationFinish(db.Pool.QueryRow(ctx, `
		UPDATE segment_recalculation_runs r
		SET claimed_at = NOW(),
		    claimed_by = $1
		WHERE id = (
			SELECT id
			FROM segment_recalculation_runs abandoned
			WHERE status IN ('queued', 'running')
			  AND COALESCE(claimed_at, created_at) < NOW() - make_interval(secs => $2)
			  AND NOT `+openSegmentRecalculationSQL("abandoned.id")+`
			ORDER BY created_at
			LIMIT 1
			FOR NO KEY UPDATE SKIP LOCKED
		)
		RETURNING id, segment_id, COALESCE(
			(SELECT max(processed_at) FROM segment_recalculation_run_activities WHERE run_id = r.id),
			started_at, created_at) < NOW() - make_interval(secs => $3)`,
		workerID, segmentRecalculationFinishLease.Seconds(), segmentRecalculationGiveUpAfter.Seconds()))
}

func scanSegmentRecalculationFinish(row pgx.Row) (*SegmentRecalculationFinish, error) {
	var claim SegmentRecalculationFinish
	err := row.Scan(&claim.RunID, &claim.SegmentID, &claim.GiveUp)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("claim segment recalculation to finish: %w", err)
	}
	return &claim, nil
}

// FinishSegmentRecalculation ends a run without open activities. It counts as
// failed if it was given up or if one of its activities failed. The total leaves
// out activities deleted meanwhile. A run that has already ended stays as it is.
func (db *DB) FinishSegmentRecalculation(ctx context.Context, runID string, givenUp bool) error {
	if _, err := db.Pool.Exec(ctx, `
		UPDATE segment_recalculation_runs r
		SET status = CASE WHEN $2 OR failed_activities > 0 THEN 'failed' ELSE 'completed' END,
		    total_activities = (SELECT count(*) FROM segment_recalculation_run_activities WHERE run_id = r.id),
		    completed_at = NOW()
		WHERE id = $1
		  AND status IN ('queued', 'running')
		  AND NOT `+openSegmentRecalculationSQL("r.id"), runID, givenUp); err != nil {
		return fmt.Errorf("finish segment recalculation: %w", err)
	}
	return nil
}

// segmentRecalculationRefreshEvery is the number of processed activities after
// which an unfinished run refreshes what depends on all efforts of the segment.
const segmentRecalculationRefreshEvery = 100

// SegmentRecalculationRefreshDue reports whether the run has reached the next
// intermediate refresh, or was ended by another process while this one worked on
// it. Failed activities count as well, so that no count occurs twice.
func (db *DB) SegmentRecalculationRefreshDue(ctx context.Context, runID string) (bool, error) {
	var due bool
	err := db.Pool.QueryRow(ctx, `
		SELECT status NOT IN ('queued', 'running')
		    OR (`+openSegmentRecalculationSQL("r.id")+` AND (processed_activities + failed_activities) % $2 = 0)
		FROM segment_recalculation_runs r WHERE id = $1`, runID, segmentRecalculationRefreshEvery).Scan(&due)
	return due, err
}
