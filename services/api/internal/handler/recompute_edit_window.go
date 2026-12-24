package handler

import (
	"context"
	"fmt"

	"github.com/skadia-app/skadia/services/api/internal/activityedit"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// keepStoredEditWindow narrows re-parsed data to the window the user trimmed
// or split the activity to, so a reprocess does not restore the whole file.
// Activities without trims or splits keep the parse unchanged.
func (h *Handler) keepStoredEditWindow(ctx context.Context, activityID, userID string, data *model.ActivityData, sportType, subType string, merged bool) error {
	window, edited, err := database.ActivityEditWindow(ctx, h.DB.Pool, activityID, userID)
	if err != nil || !edited {
		return err
	}
	shown, err := activityedit.Narrow(data, window, sportType, subType, merged)
	if err != nil {
		return fmt.Errorf("activity %s: %w", activityID, err)
	}
	// The activity stores the points of the whole recording.
	shown.Streams = data.Streams
	*data = *shown
	return nil
}
