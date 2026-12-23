package handler

import (
	"context"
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
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

func (h *Handler) UpdateActivity(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")

	update, ok := httputil.DecodeJSON[model.ActivityUpdate](w, r)
	if !ok {
		return
	}

	existing, activity, err := h.DB.UpdateActivityWithSnapshot(r.Context(), id, userID, &update)
	if errors.Is(err, database.ErrNotFound) || (err == nil && activity == nil) {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "activity not found", r.URL.Path)
		return
	}
	if err != nil {
		if writeWorkshopAssignmentConflict(w, r, err) || writeGearAssignmentConflict(w, err) {
			return
		}
		if errors.Is(err, database.ErrVirtualHeatmapRequired) {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", err.Error(), r.URL.Path)
			return
		}
		if errors.Is(err, sport.ErrNonSelectableTuple) {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", err.Error(), r.URL.Path)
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

	// Populate fusion membership fields.
	if memberships, fusionErr := h.DB.GetFusionMembershipsForMerged(r.Context(), id); fusionErr == nil {
		for _, m := range memberships {
			activity.FusionMemberships = append(activity.FusionMemberships,
				model.FusionMembershipResponse{SourceID: m.SourceID, FieldKey: m.FieldKey})
		}
	} else {
		slog.Warn("update activity: get fusion memberships failed", "id", id, "error", fusionErr)
	}
	if count, fusionErr := h.DB.CountFusionMembershipsAsSource(r.Context(), id); fusionErr == nil {
		activity.FusionSourceCount = count
	} else {
		slog.Warn("update activity: count fusion source memberships failed", "id", id, "error", fusionErr)
	}

	httputil.WriteJSON(w, http.StatusOK, activity)
}

func (h *Handler) reverseManualLocationCountry(ctx context.Context, userID string, lat, lng float64) (*enrichment.GeoResult, error) {
	if h.Stage1Deps != nil && h.Stage1Deps.Geocoder != nil {
		return h.Stage1Deps.Geocoder.Reverse(ctx, h.DB, userID, lat, lng)
	}
	return enrichment.ReverseGeocode(ctx, h.DB, userID, lat, lng)
}
