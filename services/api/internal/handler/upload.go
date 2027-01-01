package handler

import (
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/garmin"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/importdiag"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// maxFormMemory is how much of an uploaded form stays in memory while it comes
// in. Slow uploads take long, so the rest goes to temporary files.
const maxFormMemory = 32 << 20

// removeFormFiles removes the temporary files of a parsed form. The server only
// does that for the request it created, not for the copy a middleware passes on.
// Defer it before parsing: a parse that reports an error can leave files too.
func removeFormFiles(r *http.Request) {
	if r.MultipartForm == nil {
		return
	}
	if err := r.MultipartForm.RemoveAll(); err != nil {
		slog.Warn("remove multipart temp files", "reason", importdiag.LogReason(err))
	}
}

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

	maxUpload := h.effectiveMaxUploadBytes(defaultActivityUploadLimit)
	httputil.AcceptUpload(w, r)
	r.Body = http.MaxBytesReader(w, r.Body, maxUpload)
	defer removeFormFiles(r)
	if err := r.ParseMultipartForm(min(maxUpload, maxFormMemory)); err != nil {
		if httputil.WriteUploadStalled(w, r, err) {
			return
		}
		if _, isTooLarge := errors.AsType[*http.MaxBytesError](err); isTooLarge || strings.Contains(err.Error(), "http: request body too large") {
			httputil.WriteError(w, http.StatusRequestEntityTooLarge, "Payload Too Large", "file too large", "")
			return
		}
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid format", "")
		return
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
	result, err := h.importSingleFile(r.Context(), userID, fileUpload, filename, fileBytes, maxSize)
	if err != nil {
		fileUpload.writeImportFileError(w, r, err)
		return
	}
	if result.nonActivityFIT != nil {
		httputil.WriteJSON(w, http.StatusOK, fitImportResponse(*result.nonActivityFIT))
		return
	}
	if result.status == "skipped" {
		httputil.WriteJSON(w, http.StatusOK, existingUploadResponse("duplicate", result.id, result.editsKept))
		return
	}
	if result.status != "created" && (!result.multisport || result.editsKept) {
		httputil.WriteJSON(w, http.StatusOK, existingUploadResponse(result.status, result.id, result.editsKept))
		return
	}
	full := h.importedActivity(r.Context(), userID, result)
	if result.multisport {
		if full == nil {
			httputil.WriteJSON(w, http.StatusCreated, map[string]string{"parent_id": result.id})
			return
		}
		httputil.WriteJSON(w, http.StatusCreated, full)
		return
	}
	httputil.WriteJSON(w, http.StatusCreated, newActivityUploadResponse(full, result.overlapID))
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
