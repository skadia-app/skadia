package handler

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/fitimport"
	"github.com/skadia-app/skadia/services/api/internal/garmin"
	"github.com/skadia-app/skadia/services/api/internal/gpximport"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/importdiag"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
	"github.com/skadia-app/skadia/services/api/internal/tcximport"
)

func (h *Handler) Upload(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	idempKey, idempPresent, idempErr := parseIdempotencyKeyHeader(r)
	if idempErr != "" {
		httputil.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": idempErr})
		return
	}

	var maxUpload int64
	if h.Settings != nil {
		maxUpload, _ = strconv.ParseInt(h.Settings.Get("limits.max_upload_bytes").Value, 10, 64)
	}
	if maxUpload <= 0 {
		maxUpload = 52428800
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxUpload)
	if err := r.ParseMultipartForm(min(maxUpload, 32<<20)); err != nil {
		if _, isTooLarge := errors.AsType[*http.MaxBytesError](err); isTooLarge || strings.Contains(err.Error(), "http: request body too large") {
			httputil.WriteError(w, http.StatusRequestEntityTooLarge, "Payload Too Large", "file too large", "")
			return
		}
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid format", "")
		return
	}
	if r.MultipartForm != nil {
		defer func() {
			if err := r.MultipartForm.RemoveAll(); err != nil {
				slog.Warn("remove multipart temp files", "reason", importdiag.LogReason(err))
			}
		}()
	}

	file, header, err := r.FormFile("file")
	if err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "file not found", "")
		return
	}
	defer file.Close()

	fileBytes, err := io.ReadAll(file)
	if err != nil {
		if _, isTooLarge := errors.AsType[*http.MaxBytesError](err); isTooLarge {
			httputil.WriteError(w, http.StatusRequestEntityTooLarge, "Payload Too Large", "file too large", "")
			return
		}
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", importdiag.SafeErrorReason(err), "")
		return
	}

	if idempPresent {
		reqHash := computeUploadRequestHash(header.Filename, fileBytes)
		h.executeWithIdempotency(w, r, userID, routeActivitiesUpload, idempKey, reqHash, func(w http.ResponseWriter, r *http.Request) {
			h.processUploadBytes(w, r, userID, header.Filename, fileBytes, maxUpload)
		})
		return
	}
	h.processUploadBytes(w, r, userID, header.Filename, fileBytes, maxUpload)
}

func (h *Handler) processUploadBytes(w http.ResponseWriter, r *http.Request, userID, filename string, fileBytes []byte, maxSize int64) {
	// Detect format + decompress .gz if needed
	decompressed, format, decompErr := detectFormatAndDecompress(fileBytes, filename, maxSize*10)
	if decompErr != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", importdiag.SafeErrorReason(decompErr), "")
		return
	}

	// Calculate SHA256 hash on decompressed bytes
	hash := sha256.Sum256(decompressed)
	hashStr := hex.EncodeToString(hash[:])

	// Resolve user's conflict strategy for duplicate handling
	var conflictStrategy importer.ConflictStrategy
	if importSettings, settErr := h.DB.GetImportSettings(r.Context(), userID); settErr == nil && importSettings != nil {
		conflictStrategy = importer.ConflictStrategy(importSettings.ConflictStrategy)
	}

	// Route monitoring FIT files (health data, no activity created)
	if format == "fit" {
		result, routeErr := h.routeFIT(r.Context(), userID, decompressed)
		if result.Handled {
			h.recordFIT(r.Context(), userID, "upload", filename, hashStr, int64(len(decompressed)), result, routeErr)
		}
		if routeErr != nil {
			if errors.Is(routeErr, shadowfs.ErrQuotaExceeded) {
				writeMediaUploadProblem(w, r, routeErr)
				return
			}
			httputil.WriteError(w, http.StatusUnprocessableEntity, "Process Error",
				importdiag.SafeErrorReason(routeErr), "")
			return
		}
		if result.Handled {
			httputil.WriteJSON(w, http.StatusOK, fitImportResponse(result))
			return
		}
		// Not handled → activity or unknown → continue to activity import below
	}

	var data *model.ActivityData
	// For FIT files try multi-session parsing to detect multisport activities.
	// GPX and TCX always produce a single activity.
	if format == "fit" {
		activities, parseErr := fitimport.ParseMultiSessionFIT(decompressed, filename)
		if parseErr != nil {
			httputil.WriteError(w, http.StatusUnprocessableEntity, "Parse Error",
				importdiag.SafeErrorReason(parseErr), "")
			return
		}

		if len(activities) > 1 {
			// Import log for multisport FIT activity
			msSz := int64(len(decompressed))
			msTracker := h.DB.NewImportTracker(r.Context(), userID, "upload", filename, &msSz, nil, model.ImportTypeActivity)
			msTracker.Processing(r.Context())
			msTracker.SetFileHash(r.Context(), hashStr)

			store := importer.RecordingStore(h.ShadowFS, userID, filename, hashStr, decompressed, importer.MultisportActivitySchemaTagsInput(format, "upload", activities))
			msResult, msErr := h.ImportService.ProcessMultisport(r.Context(), userID, activities, decompressed, hashStr, format, filename,
				importer.ImportMetadata{SourcePlatform: "webui", ConflictStrategy: conflictStrategy, SaveOriginal: store})
			if putErr := importer.OriginalStorageError(msErr); putErr != nil {
				slog.Error("shadowfs upload for multisport failed", "reason", importdiag.LogReason(putErr))
				msTracker.Error(r.Context(), fmt.Errorf("ShadowFS upload: %w", putErr))
				httputil.WriteError(w, http.StatusInternalServerError, "Upload Error", importdiag.SafeErrorReason(putErr), "")
				return
			}
			if msErr != nil {
				msTracker.Error(r.Context(), msErr)
				httputil.WriteError(w, http.StatusInternalServerError, "Import Error", importdiag.SafeErrorReason(msErr), "")
				return
			}

			msTracker.KeptEdits(msResult.EditsKept)
			if msResult.Status == "skipped" {
				msTracker.Skipped(r.Context(), "duplicate", &msResult.ParentID)
				httputil.WriteJSON(w, http.StatusOK, existingUploadResponse("duplicate", msResult.ParentID, msResult.EditsKept))
				return
			}
			msTracker.Completed(r.Context(), msResult.ParentID)
			if msResult.EditsKept {
				httputil.WriteJSON(w, http.StatusOK, existingUploadResponse(msResult.Status, msResult.ParentID, true))
				return
			}

			// Return parent activity
			parentAct, _ := h.DB.GetActivity(r.Context(), msResult.ParentID)
			if parentAct != nil {
				httputil.WriteJSON(w, http.StatusCreated, parentAct)
			} else {
				httputil.WriteJSON(w, http.StatusCreated, map[string]string{"parent_id": msResult.ParentID})
			}

			return
		}

		data = activities[0]
	}

	var err error
	switch format {
	case "gpx":
		data, err = gpximport.ParseGPX(bytes.NewReader(decompressed), filename)
	case "tcx":
		data, err = tcximport.ParseTCX(bytes.NewReader(decompressed), filename)
	}
	if err != nil {
		slog.Error("parse failed", "format", importdiag.FileFormat(format), "reason", importdiag.LogReason(err))
		httputil.WriteError(w, http.StatusUnprocessableEntity, "Parse Error",
			importdiag.SafeErrorReason(err), "")
		return
	}

	data.FileHash = hashStr

	// Warn if sport type could not be determined
	if data.SportType == "unknown" && format == "fit" {
		slog.Warn("sport type unknown", "format", importdiag.FileFormat(format))
	} else if data.SportType == "unknown" {
		slog.Warn("sport type unknown, manual classification required", "format", importdiag.FileFormat(format))
	}

	overlapID := h.uploadOverlapID(r.Context(), userID, data)

	// Import log for a single recording
	sz := int64(len(decompressed))
	tracker := h.DB.NewImportTracker(r.Context(), userID, "upload", filename, &sz, nil, model.ImportTypeActivity)
	tracker.Processing(r.Context())
	tracker.SetFileHash(r.Context(), hashStr)

	ctx := r.Context()
	result, processErr := h.ImportService.FinishActivity(ctx, userID, data, decompressed, format, filename, importer.ImportMetadata{
		SourcePlatform: "webui", ConflictStrategy: conflictStrategy,
		SaveOriginal: importer.RecordingStore(h.ShadowFS, userID, filename, hashStr, decompressed, importer.ActivitySchemaTagsInputFromData(format, "upload", data)),
	})
	if putErr := importer.OriginalStorageError(processErr); putErr != nil {
		slog.Error("shadowfs upload failed", "reason", importdiag.LogReason(putErr))
		tracker.Error(ctx, fmt.Errorf("ShadowFS upload: %w", putErr))
		httputil.WriteError(w, http.StatusInternalServerError, "Storage Error", importdiag.SafeErrorReason(putErr), "")
		return
	}
	if processErr != nil {
		title := "Internal Error"
		if importer.PendingProcessing(processErr) {
			title = "Import Error"
		} else {
			slog.Error("process activity failed", "reason", importdiag.LogReason(processErr))
		}
		tracker.Error(ctx, processErr)
		httputil.WriteError(w, http.StatusInternalServerError, title, importdiag.SafeErrorReason(processErr), "")
		return
	}
	tracker.KeptEdits(result.EditsKept)
	if result.Status == "skipped" {
		tracker.Skipped(ctx, "duplicate", &result.ActivityID)
		httputil.WriteJSON(w, http.StatusOK, existingUploadResponse("duplicate", result.ActivityID, result.EditsKept))
		return
	}
	if result.Status != "created" {
		tracker.Completed(ctx, result.ActivityID)
		httputil.WriteJSON(w, http.StatusOK, existingUploadResponse(result.Status, result.ActivityID, result.EditsKept))
		return
	}
	h.importProfile(ctx, userID, format, data, "set user profile fields failed")
	full := h.completedImportActivity(ctx, tracker, userID, result.ActivityID, data, "upload")
	httputil.WriteJSON(w, http.StatusCreated, newActivityUploadResponse(full, overlapID))
}

func (h *Handler) importProfile(ctx context.Context, userID, format string, data *model.ActivityData, warning string) {
	if format == "fit" && data.UserProfileImport != nil {
		if err := h.DB.SetUserProfileFieldsIfNull(ctx, userID, data.UserProfileImport); err != nil {
			slog.Warn(warning, "reason", importdiag.LogReason(err))
		}
	}
}

// A response lookup failure cannot undo an already completed import.
func (h *Handler) completedImportActivity(ctx context.Context, tracker *database.ImportTracker, userID, id string, data *model.ActivityData, source string) *model.Activity {
	tracker.Completed(ctx, id)
	full, err := h.DB.GetActivity(ctx, id)
	if err != nil || full == nil {
		slog.Warn(source+": failed to fetch inserted activity", "id", id, "reason", importdiag.LogReason(err))
		return &model.Activity{ID: id, UserID: userID, SportType: data.SportType, StartedAt: data.StartedAt}
	}
	return full
}

func detectFormat(data []byte, filename string) string {
	return importutil.DetectFormat(data, filename)
}

// Keep the navigation target separate from the fixed diagnostic code.
type activityUploadResponse struct {
	model.UploadResponse
	OverlapActivityID string `json:"overlap_activity_id,omitempty"`
}

// existingUploadResponse answers an upload of a recording that is already there.
// edits_kept tells that the activity is trimmed or split and that the file,
// which holds another recording of it, therefore did not replace its own.
func existingUploadResponse(status, activityID string, editsKept bool) map[string]any {
	response := map[string]any{"status": status, "activity_id": activityID}
	if editsKept {
		response["edits_kept"] = true
	}
	return response
}

func newActivityUploadResponse(activity *model.Activity, overlapID string) activityUploadResponse {
	resp := activityUploadResponse{Activity: activity, OverlapActivityID: overlapID}
	if overlapID != "" {
		resp.Warnings = []string{"time_overlap"}
	}
	return resp
}

func (h *Handler) uploadOverlapID(ctx context.Context, userID string, data *model.ActivityData) string {
	if data.StartedAt.IsZero() || data.EndedAt.IsZero() {
		return ""
	}
	overlap, err := h.DB.CheckTimeOverlap(ctx, userID, data.StartedAt, data.EndedAt)
	if err != nil {
		slog.Error("time overlap check failed", "reason", importdiag.LogReason(err))
		return ""
	}
	if overlap == nil {
		return ""
	}
	slog.Warn("activity time overlaps with existing", "existing_id", overlap.ID)
	return overlap.ID
}

// routeFIT stores the content of a FIT file that is not an activity.
func (h *Handler) routeFIT(ctx context.Context, userID string, data []byte) (garmin.FITResult, error) {
	result, err := garmin.RouteFITByType(ctx, h.DB, h.ShadowFS, data, userID, garmin.ReadFITFileType(data))
	if err == nil && result.ImportType == model.ImportTypeSegment {
		h.startSegmentRecalculationRuns("segment-import")
	}
	return result, err
}

// recordFIT adds a FIT file that is not an activity to the import history. The
// file has been handled, so a client that has left does not prevent the entry.
func (h *Handler) recordFIT(ctx context.Context, userID, source, filename, hash string, size int64, result garmin.FITResult, err error) {
	if err != nil {
		slog.Warn("fit import failed", "source", source, "type", result.Type, "reason", importdiag.LogReason(err))
	}
	ctx = context.WithoutCancel(ctx)
	tracker := h.DB.NewImportTracker(ctx, userID, source, filename, &size, nil, result.ImportType)
	tracker.Processing(ctx)
	tracker.SetFileHash(ctx, hash)
	result.Record(ctx, tracker, err)
}

// fitImportResponse is the answer to an uploaded FIT file that is not an
// activity. The status stays "completed" for a file that added nothing;
// skip_reason tells why.
func fitImportResponse(result garmin.FITResult) map[string]any {
	response := map[string]any{"status": "completed", "data_type": "non_activity", "fit_type": result.Type}
	if result.Skipped != "" {
		response["skip_reason"] = result.Skipped
	}
	return response
}
