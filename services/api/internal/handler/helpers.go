package handler

import (
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// requireActivity loads an activity by URL param "id" and checks ownership.
// Returns (activity, activityID, true) on success, or (nil, "", false) with error written.
// An id that is not a UUID is answered 404 like an unknown activity.
func (h *Handler) requireActivity(w http.ResponseWriter, r *http.Request, userID string) (*model.Activity, string, bool) {
	activityID, ok := requireActivityID(w, r)
	if !ok {
		return nil, "", false
	}
	activity, err := h.DB.GetActivity(r.Context(), activityID)
	if err != nil {
		slog.Error("load activity failed", "id", activityID, "user_id", userID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load activity", r.URL.Path)
		return nil, "", false
	}
	if activity == nil || activity.UserID != userID {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "activity not found", r.URL.Path)
		return nil, "", false
	}
	return activity, activityID, true
}

// requireActivityID preserves the same response for invalid and unknown IDs.
func requireActivityID(w http.ResponseWriter, r *http.Request) (string, bool) {
	activityID := chi.URLParam(r, "id")
	if activityID == "" {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "missing activity ID", r.URL.Path)
		return "", false
	}
	if _, err := uuid.Parse(activityID); err != nil {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "activity not found", r.URL.Path)
		return "", false
	}
	return activityID, true
}

// requireActivityRequestIDs extracts the authenticated account and activity IDs
// for an account-bound activity request.
func requireActivityRequestIDs(w http.ResponseWriter, r *http.Request) (userID, activityID string, ok bool) {
	userID, ok = httputil.RequireUserID(w, r)
	if !ok {
		return "", "", false
	}
	activityID, ok = requireActivityID(w, r)
	if !ok {
		return "", "", false
	}
	if !databaseID(activityID) {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "activity not found", r.URL.Path)
		return "", "", false
	}
	return userID, activityID, true
}

// databaseID reports whether the database can read id as a record ID. Its
// codec accepts canonical and undashed IDs, not the other forms the UUID
// parser allows.
func databaseID(id string) bool {
	return (len(id) == 32 || len(id) == 36) && uuid.Validate(id) == nil
}

// RequireRecordIDs answers a request with a malformed ID in its path like one
// for an unknown record. It fits routes whose path parameters are all IDs.
func RequireRecordIDs(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		params := chi.RouteContext(r.Context()).URLParams
		for i, key := range params.Keys {
			// The wildcard belongs to the mounted router.
			if key != "*" && !databaseID(params.Values[i]) {
				httputil.WriteError(w, http.StatusNotFound, "Not Found", "not found", r.URL.Path)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}
