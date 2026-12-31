package dataimport

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// detachRestoredLiftsTx clears the segment effort of the restored lifts of a
// user, in the transaction that inserted them. The export leaves out the
// efforts, which are derived from the recording, so their IDs mean nothing here.
//
// A lift with an effort counted through it. Without one only a lift of the
// source heuristic counts, so the restored lift takes that source and keeps the
// review of the user. Several lifts can share one effort (a ride with a stop on
// the cable) and counted once: only one of them takes the source. The ride
// counted whole if one of them was confirmed and not rejected, and a later
// confirmation of an open one would have included it, hence the order.
// The next lift detection replaces the lifts: those it finds again stay
// confirmed, and rejected ones are kept.
func detachRestoredLiftsTx(ctx context.Context, tx pgx.Tx, userID string) error {
	if _, err := tx.Exec(ctx, `
		WITH restored AS (
			SELECT l.id, row_number() OVER (
				PARTITION BY l.activity_id, l.segment_effort_id
				ORDER BY (l.confirmed AND NOT l.rejected_by_user) DESC, l.rejected_by_user, l.started_at) AS part
			FROM activity_lift_candidates l
			JOIN activities a ON a.id = l.activity_id
			WHERE a.user_id = $1 AND l.segment_effort_id IS NOT NULL
			  AND NOT EXISTS (
				SELECT 1 FROM segment_efforts e
				WHERE e.id = l.segment_effort_id AND e.activity_id = l.activity_id)
		)
		UPDATE activity_lift_candidates l
		SET segment_effort_id = NULL,
		    source = CASE WHEN r.part = 1 THEN 'heuristic' ELSE 'osm' END
		FROM restored r
		WHERE l.id = r.id`, userID); err != nil {
		return fmt.Errorf("detach restored lifts from their efforts: %w", err)
	}
	return nil
}
