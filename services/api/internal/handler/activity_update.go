package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/activitysync"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/enrichment"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/publicerr"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

func (h *Handler) UpdateActivity(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")

	// Detect retired switches even when sent as null. Ignoring them would
	// silently apply only the other edits in the same request.
	body, ok := httputil.DecodeJSON[struct {
		model.ActivityUpdate
		LegacyStats   json.RawMessage `json:"exclude_from_stats"`
		LegacyHeatmap json.RawMessage `json:"exclude_from_heatmap"`
	}](w, r)
	if !ok {
		return
	}
	if body.LegacyStats != nil || body.LegacyHeatmap != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request",
			"use counting to edit activity exclusions", r.URL.Path)
		return
	}
	update := body.ActivityUpdate

	existing, activity, err := h.DB.UpdateActivityWithSnapshot(r.Context(), id, userID, &update)
	if errors.Is(err, database.ErrNotFound) || (err == nil && activity == nil) {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "activity not found", r.URL.Path)
		return
	}
	if err != nil {
		if writeWorkshopAssignmentConflict(w, r, err) || writeGearAssignmentConflict(w, err) {
			return
		}
		if errors.Is(err, database.ErrVirtualHeatmapRequired) || errors.Is(err, database.ErrInvalidCounting) {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", publicerr.Text(err), r.URL.Path)
			return
		}
		if errors.Is(err, sport.ErrNonSelectableTuple) {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", publicerr.Text(err), r.URL.Path)
			return
		}
		slog.Error("update activity failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to update activity", r.URL.Path)
		return
	}
	var postCommitErrs []error
	locationChanged := update.LocationLat != nil || update.LocationLng != nil
	if locationChanged {
		if err := h.DB.UpdateActivityLocationCountryFields(r.Context(), id, "", ""); err != nil {
			slog.Warn("update activity: clear manual location country failed", "id", id, "error", err)
		}
		if activity.LocationLat != nil && activity.LocationLng != nil {
			geo, err := h.reverseManualLocationCountry(r.Context(), userID, *activity.LocationLat, *activity.LocationLng)
			if err != nil {
				slog.Warn("update activity: reverse geocode manual location failed", "id", id, "error", err)
			} else if geo != nil {
				if err := h.DB.UpdateActivityLocationCountryFields(r.Context(), id, geo.Country, geo.CountryCode); err != nil {
					slog.Warn("update activity: persist manual location country failed", "id", id, "error", err)
				}
			}
		}
		if err := h.DB.RefreshActivityVisitedCountries(r.Context(), id); err != nil {
			slog.Warn("update activity: refresh visited countries failed", "id", id, "error", err)
		}
		refreshed, err := h.DB.GetActivity(r.Context(), id)
		if err != nil {
			slog.Warn("update activity: reload after location update failed", "id", id, "error", err)
			postCommitErrs = append(postCommitErrs, fmt.Errorf("reload activity after location update: %w", err))
		} else if refreshed == nil {
			slog.Warn("update activity: activity missing after location update", "id", id)
			postCommitErrs = append(postCommitErrs, fmt.Errorf("reload activity after location update: %w", database.ErrNotFound))
		} else {
			activity = refreshed
		}
	}

	reconciled, recErr := h.activitySync().ReconcileAfterChange(r.Context(), existing, activity, activitysync.ReconcileOptions{
		ForceSidecarRefresh:  activityUpdateIsEmpty(&update),
		ForceFilePathRefresh: activityUpdateAffectsFileSchema(&update),
	})
	if reconciled != nil {
		activity = reconciled
	}
	if recErr != nil {
		postCommitErrs = append(postCommitErrs, recErr)
	}
	if err := errors.Join(postCommitErrs...); err != nil {
		slog.Error("update activity: reconcile side effects failed", "id", id, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "activity updated, but side-effect reconciliation failed", r.URL.Path)
		return
	}

	h.completeActivityDetail(r.Context(), activity)

	httputil.WriteJSON(w, http.StatusOK, activity)
}

func (h *Handler) reverseManualLocationCountry(ctx context.Context, userID string, lat, lng float64) (*enrichment.GeoResult, error) {
	spot := enrichment.Spot{Lat: lat, Lng: lng}
	if h.Stage1Deps != nil && h.Stage1Deps.Geocoder != nil {
		return h.Stage1Deps.Geocoder.Reverse(ctx, h.DB, userID, spot)
	}
	return enrichment.ReverseGeocode(ctx, h.DB, userID, spot)
}
