package handler

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
)

type segmentPublishRequest struct {
	OperationID          string `json:"operation_id"`
	PrivacyZoneConfirmed bool   `json:"privacy_zone_confirmed,omitempty"`
	// SourceActivityPublishConfirmed is the earlier name of PrivacyZoneConfirmed.
	SourceActivityPublishConfirmed bool `json:"source_activity_publish_confirmed,omitempty"`
}

func decodeSegmentPublishRequest(r *http.Request) (segmentPublishRequest, error) {
	var req segmentPublishRequest
	if r.Body != nil {
		err := json.NewDecoder(r.Body).Decode(&req)
		if err != nil && !errors.Is(err, io.EOF) {
			return req, err
		}
	}
	if strings.TrimSpace(req.OperationID) == "" {
		req.OperationID = "publish:" + uuid.NewString()
	} else {
		req.OperationID = strings.TrimSpace(req.OperationID)
	}
	req.PrivacyZoneConfirmed = req.PrivacyZoneConfirmed || req.SourceActivityPublishConfirmed
	return req, nil
}

// PublishSegment transitions a non-public segment to public and queues durable
// recalculation activities so all users' matching activities are processed.
func (h *Handler) PublishSegment(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")
	isAdmin, _ := r.Context().Value(middleware.IsAdminKey).(bool)
	if !h.requireFeatureAvailable(w, r, capabilities.KeySegmentPublish) {
		return
	}
	publishReq, err := decodeSegmentPublishRequest(r)
	if err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid request body", r.URL.Path)
		return
	}

	// Get segment to verify ownership and retrieve name for job display.
	// Admins may publish lifts from map data; the database checks that.
	seg, err := h.DB.GetSegment(r.Context(), id, userID, isAdmin, false)

	if err != nil {
		slog.Error("publish segment: get segment failed", "segment_id", id, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to get segment", r.URL.Path)
		return
	}
	if seg == nil || (seg.CreatedBy != userID && !isAdmin) {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "segment not found or not owned", r.URL.Path)
		return
	}
	if seg.Visibility == "public" {
		httputil.WriteJSON(w, http.StatusOK, map[string]any{"status": "already_public"})
		return
	}

	published, runID, err := h.DB.PublishSegmentAndSeedRecalculationRun(r.Context(), id, userID, isAdmin, publishReq.OperationID, publishReq.PrivacyZoneConfirmed, map[string]any{
		"source":      "segment_publish",
		"visibility":  "user_visible",
		"entity_name": seg.Name,
	})
	if writeSegmentExposureError(w, r, err) {
		return
	}
	if errors.Is(err, database.ErrSegmentNotFound) {
		// Deleted between the check above and this call.
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "segment not found or not owned", r.URL.Path)
		return
	}
	if err != nil {
		if errors.Is(err, database.ErrRoutePublicationValidation) {
			httputil.WriteError(w, http.StatusUnprocessableEntity, "Validation Error", err.Error(), r.URL.Path)
			return
		}
		slog.Error("publish segment failed", "segment_id", id, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to publish segment", r.URL.Path)
		return
	}
	if !published {
		// Race: another request already published it between our check and this call.
		httputil.WriteJSON(w, http.StatusOK, map[string]any{"status": "already_public"})
		return
	}
	if runID == "" {
		httputil.WriteJSON(w, http.StatusOK, map[string]any{"status": "published"})
		return
	}
	h.startSegmentRecalculationRuns("segment-publish")

	httputil.WriteJSON(w, http.StatusAccepted, map[string]any{
		"status": "publish queued",
		"run_id": runID,
	})
}

const importedLiftRecalculationDetail = "the efforts of lifts imported from map data come from the lift detection; the segment cannot be recalculated"

// writeImportedLiftError answers a request that a lift imported from map data
// does not allow. It reports whether it did.
func writeImportedLiftError(w http.ResponseWriter, r *http.Request, err error, detail string) bool {
	if !errors.Is(err, database.ErrSegmentOSMLift) {
		return false
	}
	httputil.WriteProblem(w, http.StatusUnprocessableEntity, "Lift Managed By Detection", detail, "segment_lift_managed", r.URL.Path)
	return true
}

// writeSegmentExposureError answers a request that would show more people a
// segment, or another course of it, and was refused for that reason. It
// reports whether it did.
func writeSegmentExposureError(w http.ResponseWriter, r *http.Request, err error) bool {
	switch {
	case errors.Is(err, database.ErrSegmentPublishPrivacyConfirmationRequired):
		httputil.WriteProblem(w, http.StatusConflict, "Privacy Confirmation Required",
			"the segment lies in one of your active privacy zones; confirm to show it to others",
			"segment_publish_privacy_confirmation_required", r.URL.Path)
	case errors.Is(err, database.ErrSegmentNotAuthorized):
		httputil.WriteError(w, http.StatusForbidden, "Forbidden", "only the owner may show a segment to more people or change its course", r.URL.Path)
	default:
		return false
	}
	return true
}
