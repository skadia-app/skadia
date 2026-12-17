package handler

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// PatchGearReview updates the review status of a gear item.
func (h *Handler) PatchGearReview(w http.ResponseWriter, r *http.Request) {
	gearID := chi.URLParam(r, "id")
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	req, ok := httputil.DecodeJSON[model.GearReviewRequest](w, r)
	if !ok {
		return
	}
	if req.ReviewStatus != "confirmed" && req.ReviewStatus != "rejected" {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "review_status must be confirmed or rejected", r.URL.Path)
		return
	}
	if req.ReviewStatus == "rejected" {
		if err := h.DB.DeleteGear(r.Context(), userID, gearID); err != nil {
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to delete gear", r.URL.Path)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	gear, err := h.DB.UpdateGearReviewStatus(r.Context(), gearID, userID, req.ReviewStatus)
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to update review status", r.URL.Path)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, gear)
}

// ListPendingReviewGear returns gear items awaiting user review.
func (h *Handler) ListPendingReviewGear(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	items, err := h.DB.ListPendingReviewGear(r.Context(), userID)
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to list pending review gear", r.URL.Path)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, items)
}
