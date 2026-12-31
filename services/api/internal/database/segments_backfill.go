package database

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// ListActivityIDsForSegmentBackfill lists the user's activities that reach
// both ends of the GPS version active at their start, in chronological order.
func (db *DB) ListActivityIDsForSegmentBackfill(ctx context.Context, userID, segmentID string) ([]string, error) {
	rows, err := db.Pool.Query(ctx, `
		SELECT at.activity_id
		FROM activity_tracks at
		JOIN activities a ON a.id = at.activity_id
		`+activeCourseGPSV1VersionLateral("JOIN", "$1", "a.started_at", "track, eligibility_segment_type")+`
		WHERE at.track_full IS NOT NULL
		  AND sv.track IS NOT NULL
		  AND `+segmentVersionsNearSQL("at.track_full", "$1")+`
		  AND `+reachesCourseEndsSQL("at.track_full", "sv")+`
		  AND a.user_id = $2
		ORDER BY a.started_at, at.activity_id`, segmentID, userID)
	if err != nil {
		return nil, fmt.Errorf("list activity ids for segment backfill: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("list activity ids for segment backfill: %w", err)
	}
	return ids, nil
}
