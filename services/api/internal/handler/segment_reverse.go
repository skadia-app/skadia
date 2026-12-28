package handler

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/publicerr"
)

// ReverseSegment creates a new version while keeping existing efforts on
// the course and direction that originally matched.
func (h *Handler) ReverseSegment(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	segID := chi.URLParam(r, "id")
	if segID == "" {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "missing segment id", r.URL.Path)
		return
	}
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	segment := h.visibleSegmentForResults(w, r, segID, userID)
	if segment == nil {
		return
	}
	if segment.CreatedBy != userID {
		httputil.WriteError(w, http.StatusForbidden, "Forbidden", "not owner", r.URL.Path)
		return
	}
	var input struct {
		State string `json:"state"`
	}
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil && !errors.Is(err, io.EOF) {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid JSON body", r.URL.Path)
		return
	}
	err := h.DB.ReverseSegment(ctx, segID, userID, input.State)
	if writeImportedLiftError(w, r, err, importedLiftRecalculationDetail) {
		return
	}
	if err != nil {
		switch {
		case errors.Is(err, database.ErrSegmentNotFound):
			httputil.WriteError(w, http.StatusNotFound, "Not Found", "segment not found", r.URL.Path)
		case errors.Is(err, database.ErrSegmentNotAuthorized):
			httputil.WriteError(w, http.StatusForbidden, "Forbidden", "not owner", r.URL.Path)
		case errors.Is(err, database.ErrSegmentChanged):
			httputil.WriteProblem(w, http.StatusConflict, "Conflict", publicerr.Text(err), "segment_changed", r.URL.Path)
		case errors.Is(err, database.ErrSegmentVersionsReadOnly):
			httputil.WriteProblem(w, http.StatusUnprocessableEntity, "Validation Error", publicerr.Text(err), "segment_versions_read_only", r.URL.Path)
		case errors.Is(err, database.ErrSegmentStateRequired), errors.Is(err, database.ErrSegmentValidation):
			httputil.WriteError(w, http.StatusUnprocessableEntity, "Validation Error", publicerr.Text(err), r.URL.Path)
		case errors.Is(err, database.ErrLapSegmentCannotBeReversed):
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", publicerr.Text(err), r.URL.Path)
		default:
			if writeSegmentLockConflictError(w, r, err) {
				return
			}
			slog.Error("reverse segment failed", "segment_id", segID, "error", err)
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "reverse failed", r.URL.Path)
		}
		return
	}

	h.startSegmentRecalculationRuns("segment-reverse")
	httputil.WriteJSON(w, http.StatusOK, map[string]int{"efforts_updated": 0})
}
