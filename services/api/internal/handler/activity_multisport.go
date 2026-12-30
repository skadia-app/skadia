package handler

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// GetChildActivities returns all child activities for a multisport parent.
// GET /api/v1/activities/{id}/children
func (h *Handler) GetChildActivities(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")

	children, err := h.DB.GetOwnedChildActivities(r.Context(), userID, id)
	if errors.Is(err, database.ErrActivityNotFound) {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "activity not found", r.URL.Path)
		return
	}
	if errors.Is(err, database.ErrActivityDetailRead) {
		slog.Error("get child activities failed", "id", id, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to get child activities", r.URL.Path)
		return
	}
	if err != nil {
		slog.Error("get child activities: get parent failed", "id", id, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load parent activity", r.URL.Path)
		return
	}
	if children == nil {
		children = []model.Activity{}
	}

	httputil.WriteJSON(w, http.StatusOK, map[string]any{"children": children})
}

// GetCombinedTrack returns a GeoJSON FeatureCollection with one Feature per child activity track.
// GET /api/v1/activities/{id}/combined-track
func (h *Handler) GetCombinedTrack(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	activityID := chi.URLParam(r, "id")
	ctx := r.Context()

	tracks, err := h.DB.GetOwnedCombinedTracks(ctx, userID, activityID)
	if errors.Is(err, database.ErrActivityNotFound) {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "multisport activity not found", r.URL.Path)
		return
	}
	if err != nil {
		detail := "failed to load multisport activity"
		if errors.Is(err, database.ErrActivityDetailRead) {
			detail = "failed to load child activities"
		}
		slog.Error("get combined track failed", "activity_id", activityID, "detail", detail, "err", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", detail, r.URL.Path)
		return
	}

	type Feature struct {
		Type       string          `json:"type"`
		Geometry   json.RawMessage `json:"geometry"`
		Properties map[string]any  `json:"properties"`
	}

	features := make([]Feature, 0, len(tracks))
	for _, track := range tracks {
		features = append(features, Feature{
			Type:     "Feature",
			Geometry: track.Geometry,
			Properties: map[string]any{
				"activity_id": track.ActivityID,
				"sport_type":  track.SportType,
				"sub_type":    track.SubType,
				"title":       track.Title,
				"child_index": track.ChildIndex,
			},
		})
	}

	httputil.WriteJSON(w, http.StatusOK, map[string]any{
		"type":     "FeatureCollection",
		"features": features,
	})
}

// GroupActivities creates a multisport parent activity and links the given activities to it.
// POST /api/v1/activities/group
// Body: { "activity_ids": ["uuid1", "uuid2", ...], "title": "Mein Triathlon" }
func (h *Handler) GroupActivities(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	ctx := r.Context()

	var req struct {
		ActivityIDs []string `json:"activity_ids"`
		Title       string   `json:"title"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid JSON", r.URL.Path)
		return
	}
	if len(req.ActivityIDs) < 2 {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "at least 2 activities required", r.URL.Path)
		return
	}
	if len(req.ActivityIDs) > 20 {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "max 20 activities", r.URL.Path)
		return
	}

	// Load all activities and verify ownership.
	activities, err := h.DB.GetActivitiesByIDs(ctx, userID, req.ActivityIDs)
	if err != nil || len(activities) != len(req.ActivityIDs) {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "one or more activities not found", r.URL.Path)
		return
	}

	title := req.Title
	if title == "" {
		title = "Multisport"
	}

	parent := &model.Activity{
		ID:        uuid.New().String(),
		UserID:    userID,
		SportType: "multisport",
		Title:     &title,
	}
	// Use canonical IDs when matching the selection to locked memberships.
	for i, activity := range activities {
		req.ActivityIDs[i] = activity.ID
	}
	if err := h.DB.CreateMultisportGroup(ctx, parent, req.ActivityIDs); err != nil {
		switch {
		case database.IsRecordingGroupBusy(err):
			writeFusionConflict(w, r, fusionCodeBusy, "recordings are being updated")
			return
		case errors.Is(err, database.ErrFusionSource):
			writeFusionConflict(w, r, "fusion_source", "a fusion source cannot be a multisport leg")
			return
		case errors.Is(err, database.ErrUnmergedRecordings):
			writeFusionConflict(w, r, "release_recordings", err.Error())
			return
		case errors.Is(err, database.ErrSeparateFusions):
			writeFusionConflict(w, r, "independent_fusions", err.Error())
			return
		case errors.Is(err, database.ErrNotFound), errors.Is(err, database.ErrRecordingGroupsChanged):
			writeRecordingGroupError(w, r, "group activities", err)
		case errors.Is(err, database.ErrActivityAlreadyGrouped):
			httputil.WriteError(w, http.StatusConflict, "Conflict", database.ErrActivityAlreadyGrouped.Error(), r.URL.Path)
		case errors.Is(err, database.ErrActivityInRecordingGroup):
			httputil.WriteProblem(w, http.StatusConflict, "Conflict", database.ErrActivityInRecordingGroup.Error(),
				"activity_in_recording_group", r.URL.Path)
		case errors.Is(err, database.ErrActivityHasLegs):
			httputil.WriteProblem(w, http.StatusConflict, "Conflict", database.ErrActivityHasLegs.Error(),
				"activity_has_legs", r.URL.Path)
		case errors.Is(err, pgx.ErrNoRows):
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "one or more activities not found", r.URL.Path)
		default:
			slog.Error("group activities: create group failed", "error", err)
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to create multisport group", r.URL.Path)
		}
		return
	}

	httputil.WriteJSON(w, http.StatusCreated, parent)
}

// UngroupActivities dissolves a multisport group: it deletes the parent and keeps its legs.
// DELETE /api/v1/activities/{id}/group
func (h *Handler) UngroupActivities(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	parentID := chi.URLParam(r, "id")
	ctx := r.Context()

	parent, err := h.DB.GetActivity(ctx, parentID)
	if err != nil || parent == nil || parent.UserID != userID || parent.SportType != "multisport" {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "multisport activity not found", r.URL.Path)
		return
	}

	h.deleteActivity(w, r, userID, parent.ID, false)
}
