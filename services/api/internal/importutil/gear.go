package importutil

import (
	"context"
	"log/slog"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
)

// ActivityDay returns a function that names an activity without a title by its
// calendar day. One that is not stored has no activityID and goes by the zone
// of the account.
func ActivityDay(ctx context.Context, db *database.DB, userID, activityID string, start time.Time) func() string {
	return func() string {
		day, err := db.ActivityDay(ctx, userID, activityID, start)
		if err != nil {
			slog.Warn("import: activity day unknown, naming the day in UTC", "activity_id", activityID, "error", err)
			return start.UTC().Format(time.DateOnly)
		}
		return day
	}
}
