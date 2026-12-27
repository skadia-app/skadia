package handler

import (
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
		RiddenOrOwn:               r.URL.Query().Get("ridden_or_own") == "true",
		IncludeGeoJSON:            r.URL.Query().Get("include_geojson") == "true",
		Cursor:                    r.URL.Query().Get("cursor"),
		Limit:                     limit,
		SacScale:                  r.URL.Query().Get("sac_scale"),
		MtbScale:                  r.URL.Query().Get("mtb_scale"),
		Surface:                   r.URL.Query().Get("surface"),
		ElevationKind:             r.URL.Query().Get("elevation_kind"),
		VisibilityFilter:          r.URL.Query().Get("visibility"),
		ZoneHidden:                r.URL.Query().Get("zone_hidden") == "true",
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
			if !database.IsValidSegmentType(strings.TrimSpace(t)) {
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
		if err := database.ValidateRequestedSegmentElevationKind(&params.ElevationKind); err != nil {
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
		IncludeState:          userID != "",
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
