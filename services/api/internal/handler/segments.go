package handler

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
	"github.com/skadia-app/skadia/services/api/internal/tasks"
)

func (h *Handler) ListSegments(w http.ResponseWriter, r *http.Request) {
	userID := middleware.GetUserID(r.Context())
	isAdmin, _ := r.Context().Value(middleware.IsAdminKey).(bool)

	limit := 50
	if l := r.URL.Query().Get("limit"); l != "" {
		if l == "-1" {
			limit = -1
		} else if parsed, err := strconv.Atoi(l); err == nil && parsed >= 0 {
			limit = parsed
		}
	}

	name := r.URL.Query().Get("name")
	if name == "" {
		name = r.URL.Query().Get("search")
	}

	params := model.ListSegmentsParams{
		UserID:                    userID,
		IsAdmin:                   isAdmin,
		SportGroup:                r.URL.Query().Get("sport_group"),
		SegmentType:               r.URL.Query().Get("segment_type"),
		SegmentTypes:              r.URL.Query().Get("segment_types"),
		Name:                      name,
		BBox:                      r.URL.Query().Get("bbox"),
		LiftsOnlyRidden:           r.URL.Query().Get("lifts_only_ridden") == "true",
		CompletedOnly:             r.URL.Query().Get("completed_only") == "true",
		IncludeGeoJSON:            r.URL.Query().Get("include_geojson") == "true",
		Cursor:                    r.URL.Query().Get("cursor"),
		Limit:                     limit,
		SacScale:                  r.URL.Query().Get("sac_scale"),
		MtbScale:                  r.URL.Query().Get("mtb_scale"),
		Surface:                   r.URL.Query().Get("surface"),
		ElevationKind:             r.URL.Query().Get("elevation_kind"),
		VisibilityFilter:          r.URL.Query().Get("visibility"),
		DifficultyMatch:           r.URL.Query().Get("difficulty_match"),
		CourseKind:                r.URL.Query().Get("course_kind"),
		IncludeControlMapFeatures: r.URL.Query().Get("include_control_map_features") == "true",
	}
	if courseKindsRaw := r.URL.Query().Get("course_kinds"); courseKindsRaw != "" {
		if params.CourseKind != "" {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "course_kind and course_kinds are mutually exclusive", r.URL.Path)
			return
		}
		for token := range strings.SplitSeq(courseKindsRaw, ",") {
			kind := strings.TrimSpace(token)
			if !isValidCourseKind(kind) {
				httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid course_kinds parameter", r.URL.Path)
				return
			}
			params.CourseKinds = append(params.CourseKinds, kind)
		}
	}
	if params.CourseKind != "" && !isValidCourseKind(params.CourseKind) {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid course_kind parameter", r.URL.Path)
		return
	}
	if r.URL.Query().Get("include_controls") == "true" {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "include_controls is only supported on segment detail requests", r.URL.Path)
		return
	}
	if params.IncludeControlMapFeatures &&
		params.CourseKind != string(model.CourseKindCheckpointSequence) &&
		!slices.Contains(params.CourseKinds, string(model.CourseKindCheckpointSequence)) {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "include_control_map_features requires checkpoint course_kind", r.URL.Path)
		return
	}

	// Input-Validation (§5.3 Spec N2-6) — verhindert DoS via malformed Query
	if params.SegmentTypes != "" {
		for t := range strings.SplitSeq(params.SegmentTypes, ",") {
			if !isValidSegmentType(strings.TrimSpace(t)) {
				httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid segment_types parameter", r.URL.Path)
				return
			}
		}
	}

	if params.SacScale != "" && !database.IsValidSacList(params.SacScale) {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid sac_scale parameter (expect T1-T6)", r.URL.Path)
		return
	}
	if params.MtbScale != "" && !database.IsValidMtbList(params.MtbScale) {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid mtb_scale parameter (expect S0-S5)", r.URL.Path)
		return
	}
	if params.Surface != "" && !database.IsValidSurfaceList(params.Surface) {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid surface parameter", r.URL.Path)
		return
	}
	if params.ElevationKind != "" {
		if err := validateRequestedSegmentElevationKind(&params.ElevationKind); err != nil {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid elevation_kind parameter", r.URL.Path)
			return
		}
	}
	if params.VisibilityFilter != "" {
		// Dedup + clamp: build a set of whitelisted tokens, drop empties/whitespace,
		// write deterministically sorted result back to params so the DB layer
		// never sees unknown visibility tokens.
		seen := make(map[string]struct{}, 3)
		for v := range strings.SplitSeq(params.VisibilityFilter, ",") {
			v = strings.TrimSpace(v)
			if v == "" {
				continue
			}
			if v != "public" && v != "private" && v != "shared" {
				httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid visibility parameter (expect public, private, shared, or comma-separated combinations)", r.URL.Path)
				return
			}
			seen[v] = struct{}{}
		}
		// Reconstruct deterministic order.
		deduped := make([]string, 0, 3)
		for _, k := range []string{"public", "shared", "private"} {
			if _, ok := seen[k]; ok {
				deduped = append(deduped, k)
			}
		}
		params.VisibilityFilter = strings.Join(deduped, ",")
	}
	if params.DifficultyMatch != "" && params.DifficultyMatch != "any" && params.DifficultyMatch != "all" {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid difficulty_match parameter (expect any or all)", r.URL.Path)
		return
	}
	scopes := h.resolveVisibleAccessScopesForRequest(w, r, userID)
	if scopes == nil {
		return
	}
	params.VisibleAccessScopeIDs = scopes

	result, err := h.DB.ListSegments(r.Context(), params)

	if err != nil {
		slog.Error("list segments failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to list segments", r.URL.Path)
		return
	}

	httputil.WriteJSON(w, http.StatusOK, result)
}

func (h *Handler) GetSegment(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	userID := middleware.GetUserID(r.Context())
	isAdmin, _ := r.Context().Value(middleware.IsAdminKey).(bool)

	includeGeoJSON := r.URL.Query().Get("include_geojson") == "true"
	includeControls := r.URL.Query().Get("include_controls") == "true"
	includeOverlaySummary := r.URL.Query().Get("include_overlay_summary") == "true"
	scopes := h.resolveVisibleAccessScopesForRequest(w, r, userID)
	if scopes == nil {
		return
	}

	segment, err := h.DB.GetSegmentWithOptions(r.Context(), id, userID, isAdmin, database.GetSegmentOptions{
		IncludeGeoJSON:        includeGeoJSON,
		IncludeControls:       includeControls,
		IncludeOverlaySummary: includeOverlaySummary,
		VisibleAccessScopeIDs: scopes,
	})

	if err != nil {
		slog.Error("get segment failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to get segment", r.URL.Path)
		return
	}
	if segment == nil {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "segment not found", r.URL.Path)
		return
	}

	httputil.WriteJSON(w, http.StatusOK, segment)
}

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
	effectiveClimbType := "standard"
	if existing.ClimbType != nil && *existing.ClimbType != "" {
		effectiveClimbType = *existing.ClimbType
	}
	if update.ClimbType != nil {
		effectiveClimbType = *update.ClimbType
	}
	elevationKind, err := normalizeSegmentElevationKindForUpdate(
		existing.ElevationKind,
		effectiveSegType,
		effectiveClimbType,
		update.ElevationKind,
		update.ClimbType != nil,
		update.SegmentType != nil,
	)
	if err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid elevation_kind", r.URL.Path)
		return
	}
	if update.ElevationKind != nil || update.ClimbType != nil || update.SegmentType != nil || effectiveSegType == "lap" {
		update.ElevationKind = &elevationKind
	}
	if effectiveSegType == "lap" {
		standardClimb := "standard"
		update.ClimbType = &standardClimb
	}

	// Normalize historic German labels in segment_type_meta before DB write.
	if update.SegmentTypeMeta != nil && len(*update.SegmentTypeMeta) > 0 {
		var m map[string]any
		if err := json.Unmarshal(*update.SegmentTypeMeta, &m); err != nil {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "segment_type_meta: invalid JSON", r.URL.Path)
			return
		}
		if sv, ok := m["surface"].(string); ok {
			m["surface"] = normalizeSurfaceLabel(sv)
		}
		if dv, ok := m["difficulty_color"].(string); ok {
			m["difficulty_color"] = normalizeDifficultyColor(dv)
		}
		stripIncompatibleMeta(m, effectiveSegType)
		buf, err := json.Marshal(m)
		if err != nil {
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "re-marshal meta", r.URL.Path)
			return
		}
		*update.SegmentTypeMeta = buf
	}

	segment, err := h.DB.UpdateSegment(r.Context(), id, userID, isAdmin, &update)
	if err != nil {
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
