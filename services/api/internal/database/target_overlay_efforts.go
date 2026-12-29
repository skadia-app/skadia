package database

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// segmentObservationBatch is the most observations that one transaction adds for
// the efforts of a segment.
const segmentObservationBatch = 1000

// Efforts whose activity is locked at the moment are tried again a few times.
const (
	segmentObservationTries      = 4
	segmentObservationRetryPause = 500 * time.Millisecond
)

func lockSegmentEffortObservationsTx(ctx context.Context, tx pgx.Tx, segmentID string) error {
	return lockTargetSummaryTx(ctx, tx, "segment_effort_observations:"+segmentID)
}

func retireStaleSegmentEffortObservations(ctx context.Context, q Querier, segmentID string) error {
	if _, err := q.Exec(ctx, `
		UPDATE target_activity_observations o
		SET superseded_at = NOW()
		WHERE o.overlay_subject_kind = 'course'
		  AND o.subject_id = $1
		  AND o.source_type = 'segment_effort'
		  AND o.observation_type = 'matched_traversal'
		  AND o.superseded_at IS NULL
		  AND NOT EXISTS (
			SELECT 1
			FROM segment_efforts se
			WHERE se.id::text = o.source_id
			  AND se.segment_id = $1
			  AND se.superseded_at IS NULL
		  )
	`, segmentID); err != nil {
		return fmt.Errorf("retire stale segment effort observations: %w", err)
	}
	return nil
}

// RebuildTargetObservationsFromSegmentEfforts retires the observations of
// efforts that are no longer current and adds the missing ones, those of the
// efforts stored last first. It adds one batch, or all of them if complete is
// set, and returns how many it added. It fails if activities that others are
// deleting or changing stay locked for long and leave a gap.
func (db *DB) RebuildTargetObservationsFromSegmentEfforts(ctx context.Context, segmentID string, complete bool) (int, error) {
	if strings.TrimSpace(segmentID) == "" {
		return 0, fmt.Errorf("%w: segment id is required", ErrTargetOverlayValidation)
	}
	if err := retireStaleSegmentEffortObservations(ctx, db.Pool, segmentID); err != nil {
		return 0, err
	}
	total := 0
	for try := 1; ; try++ {
		passedOver := 0
		for after := (*storedEffortKey)(nil); ; {
			batch, err := db.addSegmentEffortObservations(ctx, segmentID, after)
			if err != nil {
				return total, err
			}
			total += batch.added
			passedOver += batch.passedOver
			after = batch.last
			if after == nil || !complete {
				break
			}
		}
		if passedOver == 0 {
			return total, nil
		}
		if try == segmentObservationTries {
			return total, fmt.Errorf("observations of %d segment efforts are missing: their activities are locked", passedOver)
		}
		select {
		case <-ctx.Done():
			return total, ctx.Err()
		case <-time.After(segmentObservationRetryPause):
		}
	}
}

// storedEffortKey is the place of an effort among those of its segment, ordered
// by the time they were stored.
type storedEffortKey struct {
	storedAt, startedAt time.Time
	id                  string
}

type segmentObservationResult struct {
	added int
	// passedOver counts the efforts whose activity is locked.
	passedOver int
	// last is the last effort of the batch, or nil if none follow.
	last *storedEffortKey
}

// addSegmentEffortObservations adds the missing observations of one batch of
// efforts, those stored last first or those that follow the given one. The
// summary of each version concerned is rebuilt once. Activities that someone
// else is deleting or changing are passed over, so that the batch does not wait
// for them while it holds others.
func (db *DB) addSegmentEffortObservations(ctx context.Context, segmentID string, after *storedEffortKey) (result segmentObservationResult, err error) {
	var afterStored, afterStarted *time.Time
	var afterID *string
	if after != nil {
		afterStored, afterStarted, afterID = &after.storedAt, &after.startedAt, &after.id
	}
	err = pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		if err := lockSegmentEffortObservationsTx(ctx, tx, segmentID); err != nil {
			return err
		}
		var end storedEffortKey
		var batch int
		var versions []string
		err := tx.QueryRow(ctx, `
			WITH missing AS MATERIALIZED (
				SELECT se.id, se.segment_id, se.segment_version_id, se.activity_id, se.user_id, se.started_at,
				       COALESCE(se.created_at, se.started_at) AS stored_at
				FROM segment_efforts se
				WHERE se.segment_id = $1
				  AND se.superseded_at IS NULL
				  AND ($3::timestamptz IS NULL
				       OR (COALESCE(se.created_at, se.started_at), se.started_at, se.id) < ($3, $4::timestamptz, $5::uuid))
				  AND NOT EXISTS (
					SELECT 1
					FROM target_activity_observations o
					WHERE o.overlay_subject_kind = 'course'
					  AND o.subject_id = se.segment_id
					  AND o.target_version_id = se.segment_version_id
					  AND o.source_type = 'segment_effort'
					  AND o.source_id = se.id::text
					  AND o.observation_type = 'matched_traversal'
					  AND o.superseded_at IS NULL
				  )
				ORDER BY stored_at DESC, se.started_at DESC, se.id DESC
				LIMIT $2
			),
			locked AS MATERIALIZED (
				SELECT missing.*
				FROM missing
				JOIN activities a ON a.id = missing.activity_id
				ORDER BY a.id
				FOR KEY SHARE OF a SKIP LOCKED
			),
			inserted AS (
				INSERT INTO target_activity_observations (
					overlay_subject_kind, subject_id, target_version_id, activity_id, user_id,
					observation_type, source_type, source_id, source_occurrence_key,
					source_effort_id, source_effort_started_at, source_effort_segment_version_id,
					visibility, visibility_snapshot, occurred_at
				)
				SELECT 'course', segment_id, segment_version_id, activity_id, user_id,
				       'matched_traversal', 'segment_effort', id::text,
				       -- The start as time.RFC3339Nano writes it.
				       rtrim(rtrim(to_char(started_at AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US'), '0'), '.') || 'Z',
				       id, started_at, segment_version_id,
				       'public', 'private', started_at
				FROM locked
				ON CONFLICT DO NOTHING
				RETURNING target_version_id::text AS version
			)
			SELECT stored_at, started_at, id::text,
			       (SELECT count(*) FROM missing),
			       (SELECT count(*) FROM missing) - (SELECT count(*) FROM locked),
			       (SELECT count(*) FROM inserted),
			       ARRAY(SELECT DISTINCT version FROM inserted ORDER BY version)
			FROM missing
			ORDER BY stored_at, started_at, id
			LIMIT 1
		`, segmentID, segmentObservationBatch, afterStored, afterStarted, afterID).Scan(
			&end.storedAt, &end.startedAt, &end.id, &batch, &result.passedOver, &result.added, &versions)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("add segment effort observations: %w", err)
		}
		if batch == segmentObservationBatch {
			result.last = &end
		}
		for _, version := range versions {
			if err := rebuildTargetOverlaySummaryTx(ctx, tx, "course", segmentID, &version); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return segmentObservationResult{}, err
	}
	return result, nil
}
