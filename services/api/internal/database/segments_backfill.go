package database

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// ListActivityIDsForSegmentBackfill lists the user's tracks near the GPS
// version active at each activity's start, in chronological order.
func (db *DB) ListActivityIDsForSegmentBackfill(ctx context.Context, userID, segmentID string) ([]string, error) {
	return db.listSegmentBackfill(ctx, segmentID, &userID)
}

// ListAllActivityIDsForSegmentBackfill searches across all users for publication.
func (db *DB) ListAllActivityIDsForSegmentBackfill(ctx context.Context, segmentID string) ([]string, error) {
	return db.listSegmentBackfill(ctx, segmentID, nil)
}

// ListActivityIDsForSegmentRecompute also includes activities with current
// efforts so a replacement can retire stale matches even without a nearby track.
func (db *DB) ListActivityIDsForSegmentRecompute(ctx context.Context, userID, segmentID string) ([]string, error) {
	return db.listSegmentRecompute(ctx, segmentID, &userID)
}

// ListAllActivityIDsForSegmentRecompute includes current efforts across all users.
func (db *DB) ListAllActivityIDsForSegmentRecompute(ctx context.Context, segmentID string) ([]string, error) {
	return db.listSegmentRecompute(ctx, segmentID, nil)
}

// A nil owner is reserved for the all-user methods. An empty user ID must
// still be bound and checked on both the track and existing-effort paths.
func segmentActivityCandidates(segmentID string, userID *string) (string, []any) {
	query := `
		SELECT at.activity_id
		FROM activity_tracks at
		JOIN activities a ON a.id = at.activity_id
		` + activeCourseGPSV1VersionLateral("JOIN", "$1", "a.started_at", "track") + `
		WHERE at.track_full IS NOT NULL
		  AND sv.track IS NOT NULL
		  AND ` + segmentVersionsNearSQL("at.track_full", "$1") + `
		  AND ` + segmentTracksNearSQL("at.track_full", "sv.track")
	if userID != nil {
		return query + " AND a.user_id = $2", []any{segmentID, *userID}
	}
	return query, []any{segmentID}
}

func (db *DB) listSegmentBackfill(ctx context.Context, segmentID string, userID *string) ([]string, error) {
	query, args := segmentActivityCandidates(segmentID, userID)
	query += " ORDER BY a.started_at, at.activity_id"
	rows, err := db.Pool.Query(ctx, query, args...)
	if userID == nil {
		if err != nil {
			return nil, fmt.Errorf("list all activity ids for segment backfill: %w", err)
		}
		return scanSegmentActivityIDs(rows, "")
	}
	if err != nil {
		return nil, fmt.Errorf("list activity ids for segment backfill: %w", err)
	}
	return scanSegmentActivityIDs(rows, "list activity ids for segment backfill")
}

func (db *DB) listSegmentRecompute(ctx context.Context, segmentID string, userID *string) ([]string, error) {
	candidates, args := segmentActivityCandidates(segmentID, userID)
	existing := `
		SELECT activity_id FROM segment_efforts
		WHERE segment_id = $1 AND superseded_at IS NULL`
	if userID != nil {
		existing = `
			SELECT se.activity_id FROM segment_efforts se
			JOIN activities a ON a.id = se.activity_id
			WHERE se.segment_id = $1 AND se.superseded_at IS NULL
			  AND a.user_id = $2`
	}
	rows, err := db.Pool.Query(ctx, candidates+" UNION "+existing, args...)
	if err != nil {
		if userID == nil {
			return nil, fmt.Errorf("list all activity ids for segment recompute: %w", err)
		}
		return nil, fmt.Errorf("list activity ids for segment recompute: %w", err)
	}
	return scanSegmentActivityIDs(rows, "list activity ids")
}

func scanSegmentActivityIDs(rows pgx.Rows, iterationContext string) ([]string, error) {
	defer rows.Close()

	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan activity id: %w", err)
		}
		ids = append(ids, id)
	}
	// The all-user backfill returns partial results with the original error.
	if err := rows.Err(); err != nil && iterationContext != "" {
		return nil, fmt.Errorf("%s: %w", iterationContext, err)
	}
	return ids, rows.Err()
}
