package handler

import (
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func (h *Handler) GetLaps(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	_, activityID, ok := h.requireActivity(w, r, userID)
	if !ok {
		return
	}

	laps, derived, err := h.DB.GetEffectiveLaps(r.Context(), activityID)
	if err != nil {
		slog.Error("get laps failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to get laps", r.URL.Path)
		return
	}

	setDerivedFieldsHeader(w, derived)
	httputil.WriteJSON(w, http.StatusOK, laps)
}

func (h *Handler) GetSplits(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	_, activityID, ok := h.requireActivity(w, r, userID)
	if !ok {
		return
	}

	splits, summaries, derived, err := h.DB.GetEffectiveSplits(r.Context(), activityID)
	if err != nil {
		slog.Error("get splits failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to get splits", r.URL.Path)
		return
	}

	setDerivedFieldsHeader(w, derived)
	httputil.WriteJSON(w, http.StatusOK, map[string]any{
		"splits":    splits,
		"summaries": summaries,
	})
}

func (h *Handler) GetLengths(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	activityID, ok := requireActivityID(w, r)
	if !ok {
		return
	}

	lengths, err := h.DB.GetOwnedLengths(r.Context(), userID, activityID)
	if handleActivityDetailReadError(w, r, err, "failed to get lengths") {
		return
	}

	httputil.WriteJSON(w, http.StatusOK, lengths)
}

func (h *Handler) GetClimbProEvents(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	activityID, ok := requireActivityID(w, r)
	if !ok {
		return
	}

	events, err := h.DB.GetOwnedClimbProEvents(r.Context(), userID, activityID)
	if handleActivityDetailReadError(w, r, err, "failed to get climb pro events") {
		return
	}

	httputil.WriteJSON(w, http.StatusOK, events)
}

func handleActivityDetailReadError(w http.ResponseWriter, r *http.Request, err error, readDetail string) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, database.ErrActivityNotFound) {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "activity not found", r.URL.Path)
		return true
	}
	detail := "failed to load activity"
	if errors.Is(err, database.ErrActivityDetailRead) {
		detail = readDetail
	}
	slog.Error(detail, "error", err, "path", r.URL.Path)
	httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", detail, r.URL.Path)
	return true
}

// PatchSplit updates mutable split fields (currently only climbing_grade).
// PATCH /api/v1/activities/{id}/splits/{splitId}
func (h *Handler) PatchSplit(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	_, activityID, ok := h.requireActivity(w, r, userID)
	if !ok {
		return
	}
	splitID := chi.URLParam(r, "splitId")

	update, ok := httputil.DecodeJSON[model.SplitUpdate](w, r)
	if !ok {
		return
	}

	found, err := h.DB.UpdateSplitClimbingGrade(r.Context(), activityID, splitID, update.ClimbingGrade)
	if err != nil {
		slog.Error("update split climbing grade failed", "error", err, "split_id", splitID)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to update split", r.URL.Path)
		return
	}
	if !found {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "split not found", r.URL.Path)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// setDerivedFieldsHeader lists the fields adjusted to the effective values
// in X-Derived-Fields; no header when nothing was adjusted.
func setDerivedFieldsHeader(w http.ResponseWriter, fields []string) {
	if len(fields) > 0 {
		w.Header().Set("X-Derived-Fields", strings.Join(fields, ","))
	}
}
