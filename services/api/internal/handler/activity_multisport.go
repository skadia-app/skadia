package handler

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
)

// GetChildActivities returns all child activities for a multisport parent.
// GET /api/v1/activities/{id}/children
func (h *Handler) GetChildActivities(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")

	// Verify ownership
	parent, err := h.DB.GetActivity(r.Context(), id)
	if err != nil {
		slog.Error("get child activities: get parent failed", "id", id, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load parent activity", r.URL.Path)
		return
	}
	if parent == nil || parent.UserID != userID {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "activity not found", r.URL.Path)
		return
	}

	children, err := h.DB.GetChildActivities(r.Context(), id)
	if err != nil {
		slog.Error("get child activities failed", "id", id, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to get child activities", r.URL.Path)
		return
	}
	if children == nil {
		children = []model.Activity{}
	}

	// Populate fusion membership fields — one roundtrip for all children.
	if len(children) > 0 {
		childIDs := make([]string, len(children))
		for i := range children {
			childIDs[i] = children[i].ID
		}
		membsByMerged, countsBySource, fusionErr := h.DB.GetFusionMembershipsForActivities(r.Context(), childIDs)
		if fusionErr != nil {
			slog.Error("fusion_memberships batch fetch failed — child-activities endpoint returning partial data",
				"action", "fusion_memberships_batch_error",
				"parent_id", id,
				"activity_count", len(childIDs),
				"error", fusionErr)
		} else {
			for i := range children {
				cid := children[i].ID
				for _, m := range membsByMerged[cid] {
					children[i].FusionMemberships = append(children[i].FusionMemberships,
						model.FusionMembershipResponse{SourceID: m.SourceID, FieldKey: m.FieldKey})
				}
				if c, ok := countsBySource[cid]; ok {
					children[i].FusionSourceCount = c
				}
			}
		}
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

	activity, err := h.DB.GetActivity(ctx, activityID)
	if err != nil || activity == nil || activity.UserID != userID || activity.SportType != "multisport" {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "multisport activity not found", r.URL.Path)
		return
	}

	children, err := h.DB.GetChildActivities(ctx, activityID)
	if err != nil {
		slog.Error("get combined track: failed to load child activities", "activity_id", activityID, "err", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load child activities", r.URL.Path)
		return
	}

	type Feature struct {
		Type       string          `json:"type"`
		Geometry   json.RawMessage `json:"geometry"`
		Properties map[string]any  `json:"properties"`
	}

	var features []Feature
	for i, child := range children {
		var geojson json.RawMessage
		err := h.DB.Pool.QueryRow(ctx,
			`SELECT ST_AsGeoJSON(track_full) FROM activity_tracks WHERE activity_id = $1`,
			child.ID).Scan(&geojson)
		if err != nil || len(geojson) == 0 {
			continue
		}
		title := ""
		if child.Title != nil {
			title = *child.Title
		}
		features = append(features, Feature{
			Type:     "Feature",
			Geometry: geojson,
			Properties: map[string]any{
				"activity_id": child.ID,
				"sport_type":  child.SportType,
				"title":       title,
				"child_index": i,
			},
		})
	}

	if features == nil {
		features = []Feature{}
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
	if err := h.DB.CreateMultisportGroup(ctx, parent, req.ActivityIDs); err != nil {
		if errors.Is(err, database.ErrActivityAlreadyGrouped) {
			httputil.WriteError(w, http.StatusConflict, "Conflict", database.ErrActivityAlreadyGrouped.Error(), r.URL.Path)
			return
		}
		if errors.Is(err, pgx.ErrNoRows) {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "one or more activities not found", r.URL.Path)
			return
		}
		slog.Error("group activities: create group failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to create multisport group", r.URL.Path)
		return
	}

	httputil.WriteJSON(w, http.StatusCreated, parent)
}

// UngroupActivities dissolves a multisport group: clears parent_id on all children, then deletes the parent.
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

	shutdown.Cancel("post-commit-fusion-cleanup:" + parentID)
	unlockParent, lockErr := h.DB.AcquireActivityPostProcessLock(ctx, parentID)
	if lockErr != nil {
		slog.Error("ungroup activities: acquire postprocess lock failed", "parent_id", parentID, "error", lockErr)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to lock multisport group", r.URL.Path)
		return
	}
	defer unlockParent()

	deleteCtx, deleteCancel := context.WithTimeout(context.WithoutCancel(ctx), 60*time.Second)
	defer deleteCancel()

	// Remember the children as they are detached; their parent link is gone
	// by the time the gear refresh runs.
	rows, err := h.DB.Pool.Query(deleteCtx,
		`UPDATE activities SET parent_id = NULL WHERE parent_id = $1 AND user_id = $2 RETURNING id::text`,
		parentID, userID)
	var releasedIDs []string
	if err == nil {
		releasedIDs, err = pgx.CollectRows(rows, pgx.RowTo[string])
	}
	if err != nil {
		slog.Error("ungroup activities: release children failed", "parent_id", parentID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to ungroup activities", r.URL.Path)
		return
	}

	// Clean up ShadowFS files before deleting the parent.
	h.cleanupActivityFiles(deleteCtx, userID, parentID)
	deleteErr := h.DB.DeleteMultisportParent(deleteCtx, userID, parentID)
	unlockParent()

	// Detaching already committed, even if deleting the parent failed. Give
	// the refresh its own budget and keep the original delete result.
	if len(releasedIDs) > 0 {
		gearCtx, gearCancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		if _, err := h.DB.RefreshGearUsageForActivityVisibilityChange(gearCtx, releasedIDs, userID); err != nil {
			slog.Warn("ungroup activities: refresh gear usage failed", "parent_id", parentID, "error", err)
		}
		gearCancel()
	}
	if deleteErr != nil {
		slog.Error("ungroup activities: delete parent failed", "parent_id", parentID, "error", deleteErr)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to delete multisport group", r.URL.Path)
		return
	}

	cacheCtx, cacheCancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cacheCancel()
	h.DB.InvalidateTerraIncognitaCache(cacheCtx, userID)
	w.WriteHeader(http.StatusNoContent)
}
