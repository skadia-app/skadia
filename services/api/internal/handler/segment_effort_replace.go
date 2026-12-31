package handler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
)

// segmentEffortTimeout bounds matching, waiting for locks and storing
// together. It is shorter than the claim of a recalculation run lasts.
const segmentEffortTimeout = 120 * time.Second

// replaceSegmentEfforts matches an activity against the segments of the scope
// and replaces its current efforts there. Every writer of ordinary segment
// efforts uses it; only the lift detection stores efforts of its own. With a
// claim it also ends the claimed activity of a recalculation run.
//
// Matching takes a while and holds no locks. If the activity or a segment
// changed meanwhile, nothing is stored and the match starts over, so that no
// effort is ever based on outdated data. The old efforts stay after an error.
// It returns the segments whose efforts were replaced; their counts and target
// observations are up to the caller.
func replaceSegmentEfforts(ctx context.Context, db *database.DB, scope database.SegmentMatchScope, claim *database.SegmentRecalculationActivityClaim) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, segmentEffortTimeout)
	defer cancel()
	for attempt := 1; ; attempt++ {
		match, err := matchSegments(ctx, db, scope)
		if err != nil {
			return nil, fmt.Errorf("match segments: %w", err)
		}
		if match == nil {
			return nil, nil // the activity is gone, and its efforts with it
		}
		segmentIDs, err := db.StoreSegmentMatch(ctx, scope, match, claim)
		if err == nil {
			level := slog.LevelInfo
			if claim != nil {
				level = slog.LevelDebug // a run covers many activities
			}
			slog.Log(ctx, level, "segment matching complete", "activity_id", scope.ActivityID,
				"matched", len(match.Efforts)+len(match.CheckpointEfforts), "attempt", attempt)
			return segmentIDs, nil
		}
		if attempt == database.SegmentEffortAttempts || !errors.Is(err, database.ErrSegmentMatchOutdated) && !database.IsDeadlock(err) {
			return nil, fmt.Errorf("replace segment efforts: %w", err)
		}
		slog.Info("segment matching starts over", "activity_id", scope.ActivityID, "attempt", attempt, "reason", err)
	}
}
