package handler

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func (h *Handler) ListSegmentVersionRevisions(w http.ResponseWriter, r *http.Request) {
	if !h.requireFeatureAvailable(w, r, capabilities.KeySegmentVersionWorkflow) {
		return
	}
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	limit := parseBoundedIntQuery(r, "limit", 50, 1, 100)
	offset := parseBoundedIntQuery(r, "offset", 0, 0, 100000)
	revisions, err := h.DB.ListSegmentVersionRevisions(
		r.Context(),
		chi.URLParam(r, "id"),
		userID,
		middleware.GetIsAdmin(r.Context()),
		limit,
		offset,
	)
	if err != nil {
		writeSegmentVersionWorkflowError(w, r, err)
		return
	}
	summaries := make([]segmentVersionRevisionSummary, 0, len(revisions))
	for _, revision := range revisions {
		summaries = append(summaries, segmentVersionRevisionSummaryFromModel(revision))
	}
	httputil.WriteJSON(w, http.StatusOK, map[string]any{
		"revisions": summaries,
		"limit":     limit,
		"offset":    offset,
	})
}

func (h *Handler) GetSegmentVersionRevision(w http.ResponseWriter, r *http.Request) {
	if !h.requireFeatureAvailable(w, r, capabilities.KeySegmentVersionWorkflow) {
		return
	}
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	revision, err := h.DB.GetSegmentVersionRevision(
		r.Context(),
		chi.URLParam(r, "id"),
		chi.URLParam(r, "revision_id"),
		userID,
		middleware.GetIsAdmin(r.Context()),
	)
	if err != nil {
		writeSegmentVersionWorkflowError(w, r, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, revision)
}

type segmentVersionRevisionSummary struct {
	ID                   string     `json:"id"`
	SegmentID            string     `json:"segment_id"`
	Operation            string     `json:"operation"`
	Reason               *string    `json:"reason,omitempty"`
	AffectedFromAt       *time.Time `json:"affected_from_at,omitempty"`
	AffectedUntilAt      *time.Time `json:"affected_until_at,omitempty"`
	RecalculationRunID   *string    `json:"recalculation_run_id,omitempty"`
	RollbackOfRevisionID *string    `json:"rollback_of_revision_id,omitempty"`
	CreatedAt            time.Time  `json:"created_at"`
	HasSnapshots         bool       `json:"has_snapshots"`
}

func segmentVersionRevisionSummaryFromModel(revision model.SegmentVersionRevision) segmentVersionRevisionSummary {
	return segmentVersionRevisionSummary{
		ID:                   revision.ID,
		SegmentID:            revision.SegmentID,
		Operation:            revision.Operation,
		Reason:               revision.Reason,
		AffectedFromAt:       revision.AffectedFromAt,
		AffectedUntilAt:      revision.AffectedUntilAt,
		RecalculationRunID:   revision.RecalculationRunID,
		RollbackOfRevisionID: revision.RollbackOfRevisionID,
		CreatedAt:            revision.CreatedAt,
		HasSnapshots:         len(revision.BeforeSnapshot) > 0 && len(revision.AfterSnapshot) > 0,
	}
}

func parseBoundedIntQuery(r *http.Request, key string, fallback, min, max int) int {
	raw := r.URL.Query().Get(key)
	if raw == "" {
		return fallback
	}
	value, err := strconv.Atoi(raw)
	if err != nil {
		return fallback
	}
	if value < min {
		return min
	}
	if value > max {
		return max
	}
	return value
}

func writeSegmentVersionWorkflowError(w http.ResponseWriter, r *http.Request, err error) {
	if writeImportedLiftError(w, r, err, importedLiftRecalculationDetail) {
		return
	}
	switch {
	case errors.Is(err, database.ErrSegmentNotFound):
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "segment revision not found", r.URL.Path)
	case errors.Is(err, database.ErrSegmentNotAuthorized):
		httputil.WriteError(w, http.StatusForbidden, "Forbidden", "not authorized", r.URL.Path)
	case errors.Is(err, database.ErrSegmentValidation):
		httputil.WriteError(w, http.StatusUnprocessableEntity, "Unprocessable Entity", err.Error(), r.URL.Path)
	default:
		if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok {
			switch pgErr.Code {
			case "55P03", "40001":
				httputil.WriteError(w, http.StatusServiceUnavailable, "Service Unavailable", "lock conflict, please try again", r.URL.Path)
				return
			}
		}
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "segment version workflow failed", r.URL.Path)
	}
}
