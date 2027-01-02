package handler

import (
	"context"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/importdiag"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/phototour"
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
	var activityIDs, suggestedIDs []string
	for _, item := range items {
		if id := queueActivityID(item); id != "" {
			activityIDs = append(activityIDs, id)
		}
		suggestedIDs = append(suggestedIDs, suggestedActivityIDs(item)...)
	}
	activities, err := h.DB.ActivityPreviews(ctx, userID, activityIDs)
	if err != nil {
		return nil, err
	}
	tours, err := h.DB.PhotoToursOf(ctx, userID, suggestedIDs)
	if err != nil {
		return nil, err
	}
	settled := settledSportActivities(items, activities)
	reviews := make([]importQueueReview, len(items))
	for i, item := range items {
		reviews[i] = queueReview(item)
		if activity := activities[queueActivityID(item)]; activity != nil {
			reviews[i].Activity = activity
			reviews[i].Settled = openSportQuestion(item) && settled[activity.ID]
		}
		addPhotoSuggestions(reviews[i].Metadata, suggestedActivityIDs(item), tours)
	}
	return reviews, nil
}

// suggestedActivityIDs returns the activities stored with a question about a
// photo, the most likely one first. Old questions name them in another place.
func suggestedActivityIDs(item database.ImportQueueItem) []string {
	if item.QueueType != "image_ambiguous" {
		return nil
	}
	var ids []string
	stored, _ := item.Metadata["candidate_ids"].([]any)
	for _, raw := range stored {
		if id, _ := raw.(string); id != "" {
			ids = append(ids, id)
		}
	}
	candidates, _ := item.Metadata["ambiguous_candidates"].([]any)
	for _, raw := range candidates {
		candidate, _ := raw.(map[string]any)
		if id, _ := candidate["activity_id"].(string); id != "" {
			ids = append(ids, id)
		}
	}
	return ids
}

// photoSuggestion is a tour that a photo may belong to. Its times are meant in
// its time zone.
type photoSuggestion struct {
	ActivityID    string    `json:"activity_id"`
	ActivityTitle string    `json:"activity_title"`
	StartedAt     time.Time `json:"started_at"`
	Timezone      string    `json:"timezone"`
}

// addPhotoSuggestions names the tours that the suggested activities belong to
// today, each once. Activities that are gone are left out.
func addPhotoSuggestions(metadata map[string]any, activityIDs []string, tours map[string]phototour.Tour) {
	var ids []string
	var suggestions []photoSuggestion
	for _, id := range activityIDs {
		tour, ok := tours[id]
		if !ok || slices.Contains(ids, tour.Main.ID) {
			continue
		}
		ids = append(ids, tour.Main.ID)
		suggestions = append(suggestions, photoSuggestion{
			ActivityID: tour.Main.ID, ActivityTitle: tour.Main.Title, StartedAt: tour.Main.Window.Start.UTC(), Timezone: tour.ZoneName,
		})
	}
	if len(ids) > 0 {
		metadata["candidate_ids"], metadata["ambiguous_candidates"] = ids, suggestions
	}
}

func openSportQuestion(item database.ImportQueueItem) bool {
	return item.QueueType == "sport_conflict" && item.Status == "pending"
}

// settledSportActivities returns the activities whose open sport questions are
// all settled. An answer closes every question of the activity.
func settledSportActivities(items []database.ImportQueueItem, activities map[string]*model.ActivityPreview) map[string]bool {
	questions := make(map[*model.ActivityPreview][]*model.SportConflictMeta)
	for _, item := range items {
		if activity := activities[queueActivityID(item)]; activity != nil && openSportQuestion(item) {
			questions[activity] = append(questions[activity], item.SportQuestion())
		}
	}
	settled := make(map[string]bool, len(questions))
	for activity, asked := range questions {
		settled[activity.ID] = importer.SportQuestionsSettled(asked, &activity.ActivitySummary)
	}
	return settled
}

// ResolveSettledSportConflicts handles POST /api/v1/import-queue/resolve-settled.
// It closes the sport conflicts without a contradiction; the activities keep
// their sport.
func (h *Handler) ResolveSettledSportConflicts(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	resolved, err := h.DB.CloseSettledSportQuestions(r.Context(), userID, importer.SportQuestionsSettled)
	if err != nil {
		slog.Error("resolve settled sport conflicts failed", "resolved", resolved, "reason", importdiag.LogReason(err))
		httputil.WriteProblem(w, http.StatusInternalServerError, "Internal Error", "database error", "", "")
		return
	}
	httputil.WriteJSON(w, http.StatusOK, map[string]int64{"resolved": resolved})
}

// CountIgnoredImportPhotos handles GET /api/v1/import-queue/ignored-photos.
// Imports do not ask about these photos again.
func (h *Handler) CountIgnoredImportPhotos(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	count, err := h.DB.CountIgnoredImportPhotos(r.Context(), userID)
	if httputil.HandleImportDBErr(w, r, err, "queue item not found") {
		return
	}
	httputil.WriteJSON(w, http.StatusOK, map[string]int{"count": count})
}

// ClearIgnoredImportPhotos handles DELETE /api/v1/import-queue/ignored-photos.
// The next import that contains such a photo asks about it again.
func (h *Handler) ClearIgnoredImportPhotos(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	if err := h.DB.ClearIgnoredImportPhotos(r.Context(), userID); err != nil {
		slog.Error("clear ignored import photos failed", "reason", importdiag.LogReason(err))
		httputil.WriteProblem(w, http.StatusInternalServerError, "Internal Error", "database error", "", "")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
