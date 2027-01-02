package handler

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/importdiag"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

const maxMediaUploadSize = 50 << 20 // 50 MB total

// Results follow multipart file order. The client already has the selected
// filenames and can associate each result by position, even for duplicates.
type mediaUploadResult struct {
	Status        string  `json:"status"` // "assigned" | "queued" | "duplicate" | "skipped_limit_reached" | "storage_quota_exceeded" | "error"
	ActivityID    *string `json:"activity_id,omitempty"`
	ActivityTitle *string `json:"activity_title,omitempty"`
	QueueID       *string `json:"queue_id,omitempty"`
	QueueType     *string `json:"queue_type,omitempty"`
	Error         *string `json:"error,omitempty"`
	ErrorCode     *string `json:"error_code,omitempty"`
}

// UploadMedia handles POST /api/v1/upload/media
// Accepts multipart/form-data with field "files" (multiple allowed).
// Images are EXIF-parsed and auto-assigned to activities when possible.
// Files that cannot be auto-assigned go into the import_queue.
func (h *Handler) UploadMedia(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	maxUploadBytes := h.effectiveMaxUploadBytes(maxMediaUploadSize)
	httputil.AcceptUpload(w, r)
	r.Body = http.MaxBytesReader(w, r.Body, maxUploadBytes)
	defer removeFormFiles(r)
	if err := r.ParseMultipartForm(min(maxUploadBytes, maxFormMemory)); err != nil {
		if httputil.WriteUploadStalled(w, r, err) {
			return
		}
		if _, large := errors.AsType[*http.MaxBytesError](err); large {
			httputil.WriteError(w, http.StatusRequestEntityTooLarge, "Payload Too Large", "file too large", "")
			return
		}
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "invalid format", "")
		return
	}

	files := r.MultipartForm.File["files"]
	if len(files) == 0 {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "file not found", "")
		return
	}

	results := make([]mediaUploadResult, 0, len(files))

	for _, fileHeader := range files {
		f, err := fileHeader.Open()
		if err != nil {
			errMsg := importdiag.SafeErrorReason(err)
			results = append(results, mediaUploadResult{
				Status: "error",
				Error:  &errMsg,
			})
			continue
		}

		data, err := io.ReadAll(f)
		f.Close()
		if err != nil {
			errMsg := importdiag.SafeErrorReason(err)
			results = append(results, mediaUploadResult{
				Status: "error",
				Error:  &errMsg,
			})
			continue
		}

		ct := uploadedMediaType(data, fileHeader.Filename)

		var res mediaUploadResult
		switch {
		case strings.HasPrefix(ct, "image/"):
			res = h.processMediaImage(r, userID, fileHeader.Filename, ct, data)
		case ct == "application/pdf":
			res = h.processMediaPDF(r, userID, fileHeader.Filename, ct, data)
		default:
			errMsg := "unsupported format"
			res = mediaUploadResult{
				Status: "error",
				Error:  &errMsg,
			}
		}

		results = append(results, res)
	}

	httputil.WriteJSON(w, http.StatusOK, map[string]any{"results": results})
}

// processMediaImage handles a single image file in the media upload flow.
// Tracker is created at start (status=pending) and finalised based on outcome.
// Synchronous flow — no Processing() transition needed.
func (h *Handler) processMediaImage(r *http.Request, userID, filename, ct string, data []byte) mediaUploadResult {
	hash := fmt.Sprintf("%x", sha256.Sum256(data))
	sz := int64(len(data))
	tracker := h.DB.NewImportTracker(r.Context(), userID, "upload", filename, &sz, nil, model.ImportTypePhoto)
	tracker.SetFileHash(r.Context(), hash)

	if h.ImportService == nil {
		err := errors.New("processing failed")
		tracker.Error(r.Context(), err)
		return mediaUploadResult{Status: "error", Error: new(err.Error())}
	}
	result, err := h.ImportService.ProcessOrphanPhotoWithOptions(r.Context(), userID, data, importer.PhotoMetadata{
		OriginalFilename: filename,
		ContentType:      ct,
	}, importer.PhotoProcessOptions{
		EnforceActivityPhotoLimit: true,
		Uploaded:                  true,
		Tracker:                   tracker,
	})
	if limit, ok := errors.AsType[*importer.ActivityPhotoLimitError](err); ok {
		tracker.Skipped(r.Context(), "limit_reached", &limit.ActivityID)
		return mediaUploadResult{
			Status:     "skipped_limit_reached",
			ActivityID: &limit.ActivityID,
			Error:      new("activity photo limit exceeded"),
			ErrorCode:  new(codeActivityPhotoLimitReached),
		}
	}
	if errors.Is(err, shadowfs.ErrQuotaExceeded) {
		tracker.Error(r.Context(), errors.New("storage quota exceeded"))
		return mediaUploadResult{Status: "storage_quota_exceeded", Error: new("storage quota exceeded"), ErrorCode: new(codeStorageQuotaExceeded)}
	}
	if err != nil {
		slog.Error("upload media: process photo failed", "reason", importdiag.LogReason(err))
		reason := importdiag.SafeErrorReason(err)
		tracker.Error(r.Context(), errors.New(reason))
		return mediaUploadResult{Status: "error", Error: &reason}
	}
	switch {
	case result.Status == "queued":
		// The entry already waits for the question.
		return mediaUploadResult{Status: "queued", QueueID: &result.QueueEntryID, QueueType: &result.QueueType}
	case result.Status == "duplicate" || result.Replaced:
		tracker.Skipped(r.Context(), "duplicate", &result.ActivityID)
		return mediaUploadResult{Status: "duplicate", ActivityID: &result.ActivityID}
	}
	tracker.Completed(r.Context(), result.ActivityID)
	return mediaUploadResult{Status: "assigned", ActivityID: &result.ActivityID, ActivityTitle: result.ActivityTitle}
}

// processMediaPDF handles a single PDF file in the media upload flow.
// PDFs always queue (no auto-classification yet); tracker is finalised to 'queued'.
func (h *Handler) processMediaPDF(r *http.Request, userID, filename, ct string, data []byte) mediaUploadResult {
	hash := fmt.Sprintf("%x", sha256.Sum256(data))
	sz := int64(len(data))
	tracker := h.DB.NewImportTracker(r.Context(), userID, "upload", filename, &sz, nil, model.ImportTypeDocument)
	tracker.SetFileHash(r.Context(), hash)

	res := h.queueMediaFile(r, userID, filename, ct, data, "pdf_untyped")
	if res.QueueID != nil {
		tracker.Queued(r.Context(), *res.QueueID)
	} else if res.Error != nil {
		tracker.Error(r.Context(), errors.New(*res.Error))
	} else {
		// Defensive: queueMediaFile should always return either QueueID or Error.
		tracker.Error(r.Context(), fmt.Errorf("queueMediaFile returned without QueueID or Error"))
	}
	return res
}

// queueMediaFile stores a PDF via ShadowFS and creates an import_queue entry for
// manual review. The importer asks about photos.
func (h *Handler) queueMediaFile(
	r *http.Request,
	userID, filename, ct string,
	data []byte,
	queueType string,
) mediaUploadResult {
	hash := fmt.Sprintf("%x", sha256.Sum256(data))

	rec, putErr := h.ShadowFS.Put(r.Context(), shadowfs.FileEntry{
		UserID:      userID,
		FileType:    "media",
		ContentType: ct,
		FileName:    filename,
		SizeBytes:   int64(len(data)),
		FileHash:    hash,
		Tags:        map[string]string{"queue_type": queueType},
	}, bytes.NewReader(data))
	if putErr != nil {
		if errors.Is(putErr, shadowfs.ErrQuotaExceeded) {
			errMsg := "storage quota exceeded"
			errCode := codeStorageQuotaExceeded
			return mediaUploadResult{Status: "storage_quota_exceeded", Error: &errMsg, ErrorCode: &errCode}
		}
		slog.Error("upload media: ShadowFS.Put temp failed", "reason", importdiag.LogReason(putErr))
		errMsg := importdiag.SafeErrorReason(putErr)
		return mediaUploadResult{Status: "error", Error: &errMsg}
	}
	queueFileID := rec.ID

	meta := map[string]any{
		"file_store_id":   queueFileID,
		"storage_backend": rec.StorageBackend,
		"storage_path":    rec.StoragePath,
	}

	fileSize := int64(len(data))
	storageBackend := rec.StorageBackend
	storagePath := rec.StoragePath
	qItem := database.ImportQueueItem{
		UserID:           userID,
		QueueType:        queueType,
		OriginalFilename: filename,
		ContentType:      ct,
		FileSizeBytes:    &fileSize,
		StorageBackend:   &storageBackend,
		StoragePath:      &storagePath,
		Metadata:         meta,
	}

	queueID, err := h.DB.CreateImportQueueItem(r.Context(), qItem)
	if err != nil {
		slog.Error("upload media: create queue item failed", "reason", importdiag.LogReason(err))
		// Clean up the file we already stored to avoid orphans.
		if delErr := h.ShadowFS.Delete(context.WithoutCancel(r.Context()), userID, queueFileID); delErr != nil {
			slog.Warn("upload media: ShadowFS.Delete queue rollback failed", "file_id", queueFileID, "reason", importdiag.LogReason(delErr))
		}
		errMsg := importdiag.SafeErrorReason(err)
		return mediaUploadResult{Status: "error", Error: &errMsg}
	}

	return mediaUploadResult{
		Status:    "queued",
		QueueID:   &queueID,
		QueueType: &queueType,
	}
}
