package handler

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/publicerr"
	"github.com/skadia-app/skadia/services/api/internal/shutdown"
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

	segment, err := h.DB.UpdateSegment(r.Context(), id, userID, isAdmin, &update)
	if writeSegmentExposureError(w, r, err) {
		return
	}
	if err != nil {
		if errors.Is(err, database.ErrUnsupportedNewVersion) {
			httputil.WriteProblem(w, http.StatusUnprocessableEntity, "Validation Error", publicerr.Text(err), "unsupported_field", r.URL.Path)
			return
		}
		if invalid, ok := errors.AsType[database.InvalidSegmentField](err); ok {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", invalid.Error(), r.URL.Path)
			return
		}
		if writeSegmentTypeChangeError(w, r, err) || writeSegmentSettingsError(w, r, err) {
			return
		}
		if errors.Is(err, database.ErrSegmentStateRequired) || errors.Is(err, database.ErrSegmentValidation) {
			httputil.WriteError(w, http.StatusUnprocessableEntity, "Validation Error", publicerr.Text(err), r.URL.Path)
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
				if err := h.DB.UpdateSegmentEffortRanks(dbaccount.System(ctx, dbaccount.Compare), id); err != nil {
					slog.Warn("update segment: recompute after public→private failed", "segment_id", id, "error", err)
				}
			})
		} else {
			h.goLegacyJob(r.Context(), jID, "segment_recompute", userID, func(ctx context.Context) {
				h.runSegmentToPrivateRecompute(ctx, jID, id)
			})
		}
	}

	httputil.WriteJSON(w, http.StatusOK, segment)
}

func writeSegmentLockConflictError(w http.ResponseWriter, r *http.Request, err error) bool {
	if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && (pgErr.Code == "55P03" || pgErr.Code == "40001") {
		httputil.WriteError(w, http.StatusServiceUnavailable, "Service Unavailable", "lock conflict, please try again", r.URL.Path)
		return true
	}
	return false
}

type segmentVersionMutationMeta struct {
	forbiddenMsg string
	logOp        string
	internalMsg  string
	recalcReason string
}

func (h *Handler) requireOwnedSegmentRequest(w http.ResponseWriter, r *http.Request, forbiddenMsg string, needsVersion bool) (userID, id, versionID string, ok bool) {
	userID, ok = httputil.RequireUserID(w, r)
	if !ok {
		return "", "", "", false
	}
	id = chi.URLParam(r, "id")
	versionID = chi.URLParam(r, "version")
	if id == "" || needsVersion && versionID == "" {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "missing segment or version id", r.URL.Path)
		return "", "", "", false
	}
	existing := h.visibleSegmentForResults(w, r, id, userID)
	if existing == nil {
		return "", "", "", false
	}
	if existing.CreatedBy != userID {
		httputil.WriteError(w, http.StatusForbidden, "Forbidden", forbiddenMsg, r.URL.Path)
		return "", "", "", false
	}
	return userID, id, versionID, true
}

func writeSegmentVersionMutationError(w http.ResponseWriter, r *http.Request, id, versionID string, meta segmentVersionMutationMeta, err error) {
	if writeSegmentExposureError(w, r, err) {
		return
	}
	if errors.Is(err, database.ErrSegmentNotFound) {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "segment version not found", r.URL.Path)
		return
	}
	if errors.Is(err, database.ErrSegmentNotAuthorized) {
		httputil.WriteError(w, http.StatusForbidden, "Forbidden", meta.forbiddenMsg, r.URL.Path)
		return
	}
	if writeSegmentSettingsError(w, r, err) {
		return
	}
	if errors.Is(err, database.ErrSegmentStateRequired) || errors.Is(err, database.ErrSegmentValidation) {
		httputil.WriteError(w, http.StatusUnprocessableEntity, "Validation Error", publicerr.Text(err), r.URL.Path)
		return
	}
	if writeSegmentLockConflictError(w, r, err) {
		return
	}
	slog.Error(meta.logOp, "segment_id", id, "version_id", versionID, "error", err)
	httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", meta.internalMsg, r.URL.Path)
}

func (h *Handler) finishSegmentVersionMutation(w http.ResponseWriter, r *http.Request, id, versionID string, meta segmentVersionMutationMeta, segment *model.UpdatedSegment, err error) {
	if err != nil {
		writeSegmentVersionMutationError(w, r, id, versionID, meta, err)
		return
	}
	if segment == nil {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "segment not found", r.URL.Path)
		return
	}
	if segment.RecalculationRunID != nil {
		h.startSegmentRecalculationRuns(meta.recalcReason)
	}
	httputil.WriteJSON(w, http.StatusOK, segment)
}

var (
	patchSegmentVersionMeta = segmentVersionMutationMeta{
		forbiddenMsg: "only the owner can edit segment versions",
		logOp:        "patch segment version failed",
		internalMsg:  "failed to update segment version",
		recalcReason: "segment-version-start",
	}
	deleteSegmentVersionMeta = segmentVersionMutationMeta{
		forbiddenMsg: "only the owner can remove segment versions",
		logOp:        "delete segment version failed",
		internalMsg:  "failed to remove segment version",
		recalcReason: "segment-version-removal",
	}
)

// UpdateSegmentCourse handles PUT /segments/{id}/course. Only the owner
// can replace a complete line, even on a segment an admin can edit.
func (h *Handler) UpdateSegmentCourse(w http.ResponseWriter, r *http.Request) {
	meta := segmentVersionMutationMeta{
		forbiddenMsg: "only the owner can change a segment course", logOp: "change segment course failed",
		internalMsg: "failed to change segment course", recalcReason: "segment-course",
	}
	user, id, _, ok := h.requireOwnedSegmentRequest(w, r, meta.forbiddenMsg, false)
	if !ok {
		return
	}
	const limit = 16 << 20
	var request model.SegmentCourseUpdate
	if !decodeJSONObjectBody(w, r, &request, limit, false) {
		return
	}
	segment, err := h.DB.ChangeSegmentCourse(r.Context(), id, user, request)
	if errors.Is(err, database.ErrSegmentStateRequired) {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", publicerr.Text(err), r.URL.Path)
		return
	}
	if writeSegmentCourseError(w, r, err) {
		return
	}
	h.finishSegmentVersionMutation(w, r, id, "", meta, segment, err)
}

// PatchSegmentVersion updates the start day and/or note of one version of a
// segment owned by the caller.
func (h *Handler) PatchSegmentVersion(w http.ResponseWriter, r *http.Request) {
	userID, id, versionID, ok := h.requireOwnedSegmentRequest(w, r, patchSegmentVersionMeta.forbiddenMsg, true)
	if !ok {
		return
	}
	update, ok := httputil.DecodeJSON[model.SegmentVersionUpdate](w, r)
	if !ok {
		return
	}
	segment, err := h.DB.UpdateSegmentVersion(r.Context(), id, versionID, userID, &update)
	h.finishSegmentVersionMutation(w, r, id, versionID, patchSegmentVersionMeta, segment, err)
}

// DeleteSegmentVersion retires the newest version of a segment owned by the
// caller, restores the previous version's settings and queues recalculation.
func (h *Handler) DeleteSegmentVersion(w http.ResponseWriter, r *http.Request) {
	userID, id, versionID, ok := h.requireOwnedSegmentRequest(w, r, deleteSegmentVersionMeta.forbiddenMsg, true)
	if !ok {
		return
	}
	var req model.SegmentVersionRemovalRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid JSON body", r.URL.Path)
		return
	}
	segment, err := h.DB.RemoveSegmentVersion(r.Context(), id, versionID, userID, req)
	h.finishSegmentVersionMutation(w, r, id, versionID, deleteSegmentVersionMeta, segment, err)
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
	Changed                   []model.SegmentFieldChange `json:"changed"`
	Versions                  int                        `json:"versions"`
	State                     string                     `json:"state"`
	ComparableDefault         bool                       `json:"comparable_default"`
	CurrentVersionValidFromAt *time.Time                 `json:"current_version_valid_from_at"`
	VersionsReadOnly          bool                       `json:"versions_read_only,omitempty"`
}

type segmentReasonProblem struct {
	model.ProblemDetail
	Reason string `json:"reason"`
}

func writeSegmentCourseError(w http.ResponseWriter, r *http.Request, err error) bool {
	code, title, reason := "segment_course_invalid", "Invalid Segment Course", ""
	if invalid, ok := errors.AsType[database.SegmentCourseInvalid](err); ok {
		reason = string(invalid)
	} else if locked, ok := errors.AsType[database.SegmentCourseLocked](err); ok {
		code, title, reason = "segment_course_not_editable", "Segment Course Cannot Be Changed", string(locked)
	} else {
		return false
	}
	httputil.WriteProblemBody(w, http.StatusUnprocessableEntity, segmentReasonProblem{
		Type: "https://skadia.io/errors/" + code, Title: title, Status: http.StatusUnprocessableEntity,
		Detail: publicerr.Text(err), Code: code, Instance: r.URL.Path, Reason: reason,
	})
	return true
}

// writeSegmentSettingsError answers a change of the settings of a segment that
// was refused or needs an answer first. It reports whether it did.
func writeSegmentSettingsError(w http.ResponseWriter, r *http.Request, err error) bool {
	if errors.Is(err, database.ErrSegmentChanged) {
		httputil.WriteProblem(w, http.StatusConflict, "Conflict", publicerr.Text(err), "segment_changed", r.URL.Path)
		return true
	}
	if errors.Is(err, database.ErrSegmentVersionsReadOnly) {
		httputil.WriteProblem(w, http.StatusUnprocessableEntity, "Validation Error", publicerr.Text(err), "segment_versions_read_only", r.URL.Path)
		return true
	}
	if startErr, ok := errors.AsType[*database.SegmentVersionStartInvalidError](err); ok {
		const code = "segment_version_start_invalid"
		httputil.WriteProblemBody(w, http.StatusUnprocessableEntity, segmentReasonProblem{
			Type: "https://skadia.io/errors/" + code, Title: "Invalid Version Start Date", Status: http.StatusUnprocessableEntity,
			Detail: startErr.Error(), Code: code, Instance: r.URL.Path,
			Reason: startErr.Reason,
		})
		return true
	}
	if removeErr, ok := errors.AsType[*database.SegmentVersionNotRemovableError](err); ok {
		const code = "segment_version_not_removable"
		httputil.WriteProblemBody(w, http.StatusUnprocessableEntity, segmentReasonProblem{
			Type: "https://skadia.io/errors/" + code, Title: "Version Cannot Be Removed", Status: http.StatusUnprocessableEntity,
			Detail: removeErr.Error(), Code: code, Instance: r.URL.Path,
			Reason: removeErr.Reason,
		})
		return true
	}
	if required, ok := errors.AsType[*database.SegmentChangeKindRequiredError](err); ok {
		const code = "segment_change_kind_required"
		httputil.WriteProblemBody(w, http.StatusConflict, segmentChangeKindProblem{
			Type: "https://skadia.io/errors/" + code, Title: "Kind Of Change Required", Status: http.StatusConflict,
			Detail:                    "say with version_change whether the stored values were wrong or whether the new ones apply from a chosen day",
			Code:                      code,
			Instance:                  r.URL.Path,
			Changed:                   required.Changed,
			Versions:                  required.Versions,
			State:                     required.State,
			ComparableDefault:         required.ComparableDefault,
			CurrentVersionValidFromAt: required.CurrentVersionValidFromAt,
			VersionsReadOnly:          required.VersionsReadOnly,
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
