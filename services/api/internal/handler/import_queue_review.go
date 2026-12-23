package handler

import (
	"context"

	"github.com/skadia-app/skadia/services/api/internal/database"
)

// queueActivityKey names the metadata field with the activity an item is about.
var queueActivityKey = map[string]string{
	"sport_conflict": "activity_id",
	"duplicate":      "duplicate_of",
}

func queueActivityID(item database.ImportQueueItem) string {
	id, _ := item.Metadata[queueActivityKey[item.QueueType]].(string)
	return id
}

// importQueueReviews returns the queue as the user reviews it, with the
// activities the items are about.
func (h *Handler) importQueueReviews(ctx context.Context, userID, status string) ([]importQueueReview, error) {
	items, err := h.DB.ListImportQueue(ctx, userID, status)
	if err != nil {
		return nil, err
	}
	var activityIDs []string
	for _, item := range items {
		if id := queueActivityID(item); id != "" {
			activityIDs = append(activityIDs, id)
		}
	}
	activities, err := h.DB.ActivityPreviews(ctx, userID, activityIDs)
	if err != nil {
		return nil, err
	}
	reviews := make([]importQueueReview, len(items))
	for i, item := range items {
		reviews[i] = queueReview(item)
		reviews[i].Activity = activities[queueActivityID(item)]
	}
	return reviews, nil
}
