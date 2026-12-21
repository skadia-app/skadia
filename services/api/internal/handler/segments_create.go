package handler

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
)

func (h *Handler) CreateSegment(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	create, ok := httputil.DecodeJSON[model.SegmentCreate](w, r)
	if !ok {
		return
	}
	if create.Name == "" {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "name is required", r.URL.Path)
		return
	}
	if create.CourseKind != "" && !isValidCourseKind(create.CourseKind) {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid course_kind", r.URL.Path)
		return
	}
	if create.CourseKind == string(model.CourseKindCheckpointSequence) {
		if create.GeoJSONTrack != "" {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "geojson_track is not matching authority for checkpoint courses", r.URL.Path)
			return
		}
		if create.SportGroup == "" {
			create.SportGroup = "generic"
		}
		if create.Visibility == "" {
			create.Visibility = "public"
			if create.SourceActivityID != nil {
				create.Visibility = "private"
			}
		} else if create.Visibility != "public" && create.Visibility != "private" && create.Visibility != "shared" {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "visibility must be 'public', 'private', or 'shared'", r.URL.Path)
			return
		}
		if !h.requireSourceActivityPublishConfirmation(w, r, userID, create.SourceActivityID, create.Visibility, create.SourceActivityPublishConfirmed) {
			return
		}
		segment, err := h.DB.CreateCheckpointCourse(r.Context(), userID, &model.CheckpointCourseCreate{
			Name:                           create.Name,
			Description:                    create.Description,
			SportGroup:                     create.SportGroup,
			Visibility:                     create.Visibility,
			AccessScopeID:                  create.AccessScopeID,
			AllowedPredicates:              create.AllowedPredicates,
			Controls:                       create.Controls,
			SourceActivityID:               create.SourceActivityID,
			SourceActivityPublishConfirmed: create.SourceActivityPublishConfirmed,
		})
		if err != nil {
			slog.Error("create checkpoint course failed", "error", err)
			status := http.StatusInternalServerError
			title := "Internal Error"
			msg := "failed to create checkpoint course"
			if errors.Is(err, database.ErrSegmentValidation) {
				status = http.StatusBadRequest
				title = "Bad Request"
				msg = err.Error()
			}
			httputil.WriteError(w, status, title, msg, r.URL.Path)
			return
		}
		httputil.WriteJSON(w, http.StatusCreated, segment)
		return
	}
	if create.GeoJSONTrack == "" {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "geojson_track is required", r.URL.Path)
		return
	}
	if create.SportGroup == "" {
		create.SportGroup = "generic"
	}
	if create.SegmentType == "" {
		create.SegmentType = "standard"
	}
	if !isValidSegmentType(create.SegmentType) {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid segment_type", r.URL.Path)
		return
	}
	if create.TerrainType == "" && create.SegmentType == "lift" {
		create.TerrainType = "lift"
	} else if create.TerrainType == "" {
		create.TerrainType = "standard"
	}
	if create.ClimbType == "" {
		create.ClimbType = "standard"
	}
	// Lift segments always get bergfahrt as default climb_type
	if create.TerrainType == "lift" && create.ClimbType == "standard" {
		create.ClimbType = "bergfahrt"
	}
	elevationKind, err := normalizeSegmentElevationKindForCreate(create.SegmentType, create.ClimbType, create.ElevationKind)
	if err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid elevation_kind", r.URL.Path)
		return
	}
	create.ElevationKind = &elevationKind
	if create.SegmentType == "lap" {
		create.ClimbType = "standard"
	}

	if create.Visibility == "" {
		create.Visibility = "public"
	} else if create.Visibility != "public" && create.Visibility != "private" && create.Visibility != "shared" {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "visibility must be 'public', 'private', or 'shared'", r.URL.Path)
		return
	}

	var sourceActivity *model.Activity
	if create.SourceActivityID != nil {
		var err error
		sourceActivity, err = h.DB.GetActivity(r.Context(), *create.SourceActivityID)
		if err != nil {
			slog.Error("create segment: load source activity failed", "error", err)
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load source activity", r.URL.Path)
			return
		}
		if sourceActivity == nil || sourceActivity.UserID != userID {
			httputil.WriteError(w, http.StatusNotFound, "Not Found", "source activity not found", r.URL.Path)
			return
		}
		if !h.requireSourceActivityPublishConfirmation(w, r, userID, create.SourceActivityID, create.Visibility, create.SourceActivityPublishConfirmed) {
			return
		}
	}

	// Normalize historic German labels in segment_type_meta before DB write.
	if len(create.SegmentTypeMeta) > 0 {
		var m map[string]any
		if err := json.Unmarshal(create.SegmentTypeMeta, &m); err != nil {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "segment_type_meta: invalid JSON", r.URL.Path)
			return
		}
		if sv, ok := m["surface"].(string); ok {
			m["surface"] = normalizeSurfaceLabel(sv)
		}
		if dv, ok := m["difficulty_color"].(string); ok {
			m["difficulty_color"] = normalizeDifficultyColor(dv)
		}
		stripIncompatibleMeta(m, create.SegmentType)
		buf, err := json.Marshal(m)
		if err != nil {
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "re-marshal meta", r.URL.Path)
			return
		}
		create.SegmentTypeMeta = buf
	}

	segment, err := h.DB.CreateSegment(r.Context(), userID, &create)
	if err != nil {
		if errors.Is(err, database.ErrSegmentValidation) {
			httputil.WriteError(w, http.StatusUnprocessableEntity, "Validation Error", err.Error(), r.URL.Path)
			return
		}
		if strings.Contains(err.Error(), "lap segment must be a closed loop") {
			httputil.WriteError(w, http.StatusUnprocessableEntity, "Validation Error", err.Error(), r.URL.Path)
			return
		}
		slog.Error("create segment failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to create segment", r.URL.Path)
		return
	}

	httputil.WriteJSON(w, http.StatusCreated, segment)

	// Backfill: match new segment against all existing activities asynchronously.
	// Backfill uses the same segment visibility predicate as candidate matching:
	// public, owned, admin, or shared through a live viewer grant.
	segID := segment.ID
	shutdown.Go("segment-backfill-"+segID, func(ctx context.Context) {
		h.backfillSegmentEfforts(ctx, userID, segID, sourceActivity)
	})
}

func (h *Handler) requireSourceActivityPublishConfirmation(w http.ResponseWriter, r *http.Request, userID string, sourceActivityID *string, visibility string, confirmed bool) bool {
	if sourceActivityID == nil || visibility == "private" {
		return true
	}
	intersects, err := h.DB.ActivityTrackIntersectsActivePrivacyZones(r.Context(), userID, *sourceActivityID)
	if err != nil {
		slog.Error("source activity privacy-zone check failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to check source activity privacy zones", r.URL.Path)
		return false
	}
	if !intersects || confirmed {
		return true
	}
	httputil.WriteError(w, http.StatusConflict, "Privacy Confirmation Required", "source activity intersects an active privacy zone; confirm publishing the exact segment/course geometry", r.URL.Path)
	return false
}

func (h *Handler) matchSourceActivityForSegment(ctx context.Context, userID, segmentID string, act *model.Activity) {
	matchCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()

	subType := ""
	if act.SubType != nil {
		subType = *act.SubType
	}
	before := time.Now()
	if err := h.recomputeSegmentEffortsForActivity(matchCtx, segmentID, act.ID, userID); err != nil {
		slog.Warn("create segment: source activity match failed",
			"segment_id", segmentID,
			"activity_id", act.ID,
			"sport_type", act.SportType,
			"sub_type", subType,
			"error", err)
	}
	slog.Info("create segment: source activity match attempted",
		"segment_id", segmentID,
		"activity_id", act.ID,
		"duration_ms", time.Since(before).Milliseconds())
}

func (h *Handler) backfillSegmentEfforts(ctx context.Context, userID, segmentID string, sourceActivity *model.Activity) {
	if sourceActivity != nil {
		h.matchSourceActivityForSegment(ctx, userID, segmentID, sourceActivity)
	}

	ids, err := h.DB.ListActivityIDsForSegmentBackfill(ctx, userID, segmentID)
	if err != nil {
		slog.Error("segment backfill: list activities failed",
			"segment_id", segmentID, "error", err)
		return
	}
	slog.Info("segment backfill: starting",
		"segment_id", segmentID, "activity_count", len(ids))
	for _, actID := range ids {
		if sourceActivity != nil && actID == sourceActivity.ID {
			continue
		}
		if err := h.recomputeSegmentEffortsForActivity(ctx, segmentID, actID, userID); err != nil {
			slog.Warn("segment backfill: activity match failed",
				"segment_id", segmentID,
				"activity_id", actID,
				"error", err)
		}
	}
	if err := h.DB.UpdateSegmentEffortRanks(ctx, segmentID); err != nil {
		slog.Warn("segment backfill: final rank update failed", "segment_id", segmentID, "error", err)
	}
	slog.Info("segment backfill: done", "segment_id", segmentID)
}
