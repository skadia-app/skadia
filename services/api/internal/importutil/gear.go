package importutil

import (
	"context"
	"log/slog"
	"slices"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// AccountGear is the gear of one account during an import.
type AccountGear []model.Gear

// LoadGear reads the gear of the account once for an import module.
func LoadGear(ctx context.Context, db *database.DB, userID string) (AccountGear, error) {
	return db.ListGear(ctx, userID, "")
}

// Select returns the gear with the given IDs in their order.
func (a AccountGear) Select(ids []string) []model.Gear {
	var out []model.Gear
	for _, id := range ids {
		if i := slices.IndexFunc(a, func(g model.Gear) bool { return g.ID == id }); i >= 0 {
			out = append(out, a[i])
		}
	}
	return out
}

// AddEditsReview tells the account that a trimmed or split activity kept its
// recording. name returns what identifies the activity.
func AddEditsReview(notes *[]ReviewNote, name func() string, kept bool) {
	if kept {
		AddReview(notes, ReviewEditsKept, name())
	}
}

// AddGearReview tells the account what became of the gear a source names for
// an activity. name returns what identifies the activity and is only asked for
// when there is something to tell, status is that of its import, and open
// reports that gear stays unassigned without the account being asked.
func AddGearReview(notes *[]ReviewNote, name func() string, status string, open bool, gear model.GearOutcome) {
	if gear.Proposed {
		reason := ReviewKnownActivity
		if status == "created" {
			reason = ReviewNewActivity
		}
		AddReview(notes, reason, name())
	}
	if (open || gear.Missing) && status != "skipped" {
		AddReview(notes, ReviewActivityGear, name())
	}
	if gear.Inactive {
		AddReview(notes, ReviewInactiveGear, name())
	}
}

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
