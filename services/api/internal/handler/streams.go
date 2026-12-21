package handler

import (
	"log/slog"
	"net/http"
	"slices"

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
	activity, activityID, ok := h.requireActivity(w, r, userID)
	if !ok {
		return
	}

	// values=effective (default) returns effective distance, speed and
	// grade; values=stored returns the stored rows.
	var (
		streams []model.StreamResponse
		err     error
	)
	switch r.URL.Query().Get("values") {
	case "", "effective":
		// The fields replaced or dropped are reported with the value
		// check (value_check.derived_fields).
		streams, _, err = h.DB.GetEffectiveStreams(r.Context(), activityID)
	case "stored":
		// A fusion preview reads the same ordered sources as the merge.
		ids := []string{activityID}
		if activity.SportType == "multisport" {
			ids, err = h.DB.GetFusionTrackIDs(r.Context(), userID, activityID)
		}
		for _, id := range ids {
			var points []model.StreamResponse
			points, err = h.DB.GetStreams(r.Context(), id)
			if err != nil {
				break
			}
			if len(ids) == 1 {
				streams = points
			} else {
				streams = append(streams, points...)
			}
		}
		if len(ids) > 1 {
			slices.SortStableFunc(streams, func(a, b model.StreamResponse) int { return a.Time.Compare(b.Time) })
		}
	default:
		httputil.WriteProblem(w, http.StatusBadRequest, "Bad Request", "values must be effective or stored", "invalid_values", r.URL.Path)
		return
	}
	if err != nil {
		slog.Error("get streams failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to get streams", r.URL.Path)
		return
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
	activityID, ok := requireActivityID(w, r)
	if !ok {
		return
	}

	// The UUID parser also accepts forms that the database codec cannot encode.
	switch len(activityID) {
	case 32, 36:
		// Retain both undashed and canonical IDs already accepted by this route.
	default:
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "activity not found", r.URL.Path)
		return
	}

	track, err := h.DB.GetOwnedActivityTrack(r.Context(), userID, activityID)
	if err != nil {
		slog.Error("get activity track failed", "activity_id", activityID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to get activity track", r.URL.Path)
		return
	}

	if track == nil {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "activity not found", r.URL.Path)
		return
	}

	httputil.WriteJSON(w, http.StatusOK, track)
}
