package handler

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

func (h *Handler) UpdateSegment(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")
	isAdmin, _ := r.Context().Value(middleware.IsAdminKey).(bool)

	// Load existing segment: pass userID so own/private/shared segments are visible,
	// and isAdmin so admins can edit any segment they can read.
	existing, err := h.DB.GetSegment(r.Context(), id, userID, isAdmin, false)

	if err != nil {
		slog.Error("update segment: get segment failed", "id", id, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load segment", r.URL.Path)
		return
	}
	if existing == nil {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "segment not found", r.URL.Path)
		return
	}
	if existing.CreatedBy != userID && !isAdmin {
		httputil.WriteError(w, http.StatusForbidden, "Forbidden", "only the owner can edit this segment", r.URL.Path)
		return
	}

	update, ok := httputil.DecodeJSON[model.SegmentUpdate](w, r)
	if !ok {
		return
	}

	if len(update.NewVersion) > 0 {
		httputil.WriteProblem(w, http.StatusUnprocessableEntity, "Validation Error", "new_version is no longer supported; use version_change", "unsupported_field", r.URL.Path)
		return
	}

	// Validate visibility value (clean 400 instead of DB CHECK constraint 500).
	if update.Visibility != nil && *update.Visibility != "public" && *update.Visibility != "private" && *update.Visibility != "shared" {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "visibility must be 'public', 'private', or 'shared'", r.URL.Path)
		return
	}

	// Block private→public via UpdateSegment — must use POST /segments/{id}/publish endpoint
	// which triggers a full recompute for all users' activities.
	if update.Visibility != nil && *update.Visibility == "public" && (existing.Visibility == "private" || existing.Visibility == "shared") {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "use POST /segments/{id}/publish to publish a non-public segment", r.URL.Path)
		return
	}

	// Validate segment_type if set — restrict to canonical enum values.
	// (The frontend segment-type picker sends this; without validation the DB
	// CHECK constraint would yield a 500 instead of a clean 400.)
	if update.SegmentType != nil {
		if !isValidSegmentType(*update.SegmentType) {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid segment_type", r.URL.Path)
			return
		}
	}

	// Effective segment_type after this update — used to strip incompatible meta.
	effectiveSegType := existing.SegmentType
	if update.SegmentType != nil {
		effectiveSegType = *update.SegmentType
	}
	segmentTypeChanged := effectiveSegType != existing.SegmentType
	effectiveClimbType := "standard"
	if existing.ClimbType != nil && *existing.ClimbType != "" {
		effectiveClimbType = *existing.ClimbType
	}
	climbTypeChanged := update.ClimbType != nil && *update.ClimbType != effectiveClimbType
	if climbTypeChanged {
		effectiveClimbType = *update.ClimbType
	}
	elevationKind, err := normalizeSegmentElevationKindForUpdate(
		existing.ElevationKind,
		effectiveSegType,
		effectiveClimbType,
		update.ElevationKind,
		climbTypeChanged,
		segmentTypeChanged,
	)
	if err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid elevation_kind", r.URL.Path)
		return
	}
	if update.ElevationKind != nil || climbTypeChanged || segmentTypeChanged || effectiveSegType == database.SegmentTypeLap {
		update.ElevationKind = &elevationKind
	}
	if effectiveSegType == database.SegmentTypeLap {
		standardClimb := "standard"
		update.ClimbType = &standardClimb
	}

	if update.SegmentTypeMeta != nil && len(*update.SegmentTypeMeta) > 0 {
		meta, err := normalizeSegmentTypeMeta(*update.SegmentTypeMeta, effectiveSegType)
		if err != nil {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "segment_type_meta: invalid JSON", r.URL.Path)
			return
		}
		update.SegmentTypeMeta = &meta
	}

	segment, err := h.DB.UpdateSegment(r.Context(), id, userID, isAdmin, &update)
	if writeSegmentExposureError(w, r, err) {
		return
	}
	if err != nil {
		if writeSegmentTypeChangeError(w, r, err) || writeSegmentSettingsError(w, r, err) {
			return
		}
		if errors.Is(err, database.ErrSegmentValidation) {
			httputil.WriteError(w, http.StatusUnprocessableEntity, "Validation Error", err.Error(), r.URL.Path)
			return
		}
		slog.Error("update segment failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to update segment", r.URL.Path)
		return
	}
	if segment == nil {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "segment not found", r.URL.Path)
		return
	}

	if segment.RecalculationRunID != nil {
		h.startSegmentRecalculationRuns("segment-correction")
	}

	// If switching public→private: recompute counts so effort_count/athlete_count
	// no longer include other users' efforts. Track as background_job (ActiveJobsIndicator).
	if update.Visibility != nil && *update.Visibility == "private" && existing.Visibility == "public" {
		entityName := existing.Name
		jID, err := h.insertSegmentRanksJob(r.Context(), userID, id, entityName)
		if err != nil {
			// Without a row (e.g. another recompute of this user is running)
			// the counts are still refreshed, just not shown as a job.
			slog.Warn("update segment: recompute job row not created", "segment_id", id, "error", err)
			shutdown.Go("segment-to-private-"+id, func(ctx context.Context) {
				if err := h.DB.UpdateSegmentEffortRanks(ctx, id); err != nil {
					slog.Warn("update segment: recompute after public→private failed", "segment_id", id, "error", err)
				}
			})
		} else {
			tasks.GoJob(jID, func(ctx context.Context) {
				h.runSegmentToPrivateRecompute(ctx, jID, id)
			})
		}
	}

	httputil.WriteJSON(w, http.StatusOK, segment)
}

// DeleteSegments bulk-deletes multiple segments owned by the authenticated user.
//
// DELETE /api/v1/segments
// Body: {"ids": ["uuid1", "uuid2", ...]}
// OSM-imported lift segments are silently skipped (not counted in the response).
func (h *Handler) DeleteSegments(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	body, ok := httputil.DecodeJSON[struct {
		IDs []string `json:"ids"`
	}](w, r)
	if !ok {
		return
	}
	if len(body.IDs) == 0 {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "ids array required", r.URL.Path)
		return
	}
	if len(body.IDs) > 500 {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "max 500 ids per request", r.URL.Path)
		return
	}

	count, err := h.DB.DeleteSegments(r.Context(), body.IDs, userID)
	if err != nil {
		slog.Error("bulk delete segments failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to delete segments", r.URL.Path)
		return
	}

	httputil.WriteJSON(w, http.StatusOK, map[string]int64{"deleted": count})
}

func (h *Handler) DeleteSegment(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")
	isAdmin, _ := r.Context().Value(middleware.IsAdminKey).(bool)

	if err := h.DB.DeleteSegment(r.Context(), userID, id, isAdmin); err != nil {
		if errors.Is(err, database.ErrSegmentOSMLift) {
			httputil.WriteError(w, http.StatusForbidden, "Forbidden", "OSM-imported lift segments cannot be deleted", r.URL.Path)
			return
		}
		// Return 404 for both not-found and not-authorized — prevents segment existence oracle.
		if errors.Is(err, database.ErrSegmentNotFound) || errors.Is(err, database.ErrSegmentNotAuthorized) {
			httputil.WriteError(w, http.StatusNotFound, "Not Found", "segment not found", r.URL.Path)
			return
		}
		slog.Error("delete segment failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to delete segment", r.URL.Path)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// writeSegmentTypeChangeError answers an attempt to turn a segment into a lap
// course or back, and reports whether err is one.
func writeSegmentTypeChangeError(w http.ResponseWriter, r *http.Request, err error) bool {
	if !errors.Is(err, database.ErrSegmentTypeChangeUnsupported) {
		return false
	}
	httputil.WriteProblem(w, http.StatusUnprocessableEntity, "Validation Error", database.ErrSegmentTypeChangeUnsupported.Error(), "segment_type_change_unsupported", r.URL.Path)
	return true
}

// segmentChangeKindProblem asks for version_change and lists what it is about.
type segmentChangeKindProblem struct {
	model.ProblemDetail
	Changed  []model.SegmentFieldChange `json:"changed"`
	Versions int                        `json:"versions"`
}

// writeSegmentSettingsError answers a change of the settings of a segment that
// was refused or needs an answer first. It reports whether it did.
func writeSegmentSettingsError(w http.ResponseWriter, r *http.Request, err error) bool {
	if required, ok := errors.AsType[*database.SegmentChangeKindRequiredError](err); ok {
		const code = "segment_change_kind_required"
		httputil.WriteProblemBody(w, http.StatusConflict, segmentChangeKindProblem{
			Type: "https://skadia.io/errors/" + code, Title: "Kind Of Change Required", Status: http.StatusConflict,
			Detail: "say with version_change whether the stored values were wrong or whether the new ones apply from now on",
			Code:   code, Instance: r.URL.Path,
			Changed:  required.Changed,
			Versions: required.Versions,
		})
		return true
	}
	if errors.Is(err, database.ErrSegmentSettingsOwnerOnly) {
		httputil.WriteProblem(w, http.StatusForbidden, "Forbidden", database.ErrSegmentSettingsOwnerOnly.Error(),
			"segment_settings_owner_only", r.URL.Path)
		return true
	}
	return writeImportedLiftError(w, r, err, "only name, description and access of a lift imported from map data can be changed")
}
