package handler

import (
	"log/slog"
	"net/http"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func (h *Handler) GetActivityDeveloperFields(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	_, activityID, ok := h.requireActivity(w, r, userID)
	if !ok {
		return
	}

	fields, err := h.DB.GetDeveloperFieldsForActivity(r.Context(), activityID)
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to get developer fields", r.URL.Path)
		return
	}
	if fields == nil {
		fields = []database.DeveloperFieldInfo{}
	}

	httputil.WriteJSON(w, http.StatusOK, fields)
}

func (h *Handler) GetStreams(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	_, activityID, ok := h.requireActivity(w, r, userID)
	if !ok {
		return
	}

	// values=effective (default) returns effective distance, speed and
	// grade; values=stored returns the stored rows.
	var (
		streams []model.StreamResponse
		meta    database.EffectiveStreamMeta
		err     error
	)
	switch r.URL.Query().Get("values") {
	case "", "effective":
		streams, meta, err = h.DB.GetEffectiveStreams(r.Context(), activityID)
	case "stored":
		streams, err = h.DB.GetStreams(r.Context(), activityID)
	default:
		httputil.WriteProblem(w, http.StatusBadRequest, "Bad Request", "values must be effective or stored", "invalid_values", r.URL.Path)
		return
	}
	if err != nil {
		slog.Error("get streams failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to get streams", r.URL.Path)
		return
	}

	if len(meta.DerivedFields) > 0 {
		w.Header().Set("X-Derived-Fields", strings.Join(meta.DerivedFields, ","))
	}
	httputil.WriteJSON(w, http.StatusOK, streams)
}

// GetActivityTrack returns the full-resolution track coordinates ([lng, lat])
// from activity_tracks.track_full for the authenticated owner's activity.
//
// GET /api/v1/activities/{id}/track (ScopeActivitiesRead)
func (h *Handler) GetActivityTrack(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	_, activityID, ok := h.requireActivity(w, r, userID)
	if !ok {
		return
	}

	track, err := h.DB.GetActivityTrack(r.Context(), activityID)
	if err != nil {
		slog.Error("get activity track failed", "activity_id", activityID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to get activity track", r.URL.Path)
		return
	}

	httputil.WriteJSON(w, http.StatusOK, track)
}
