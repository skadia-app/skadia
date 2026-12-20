package handler

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"strings"
	"time"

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
	r.Body = http.MaxBytesReader(w, r.Body, maxUploadBytes)
	if err := r.ParseMultipartForm(maxUploadBytes); err != nil {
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

		ct := detectUploadedMediaContentType(fileHeader.Filename, data)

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

	finaliseQueued := func(res mediaUploadResult) mediaUploadResult {
		switch {
		case res.QueueID != nil:
			tracker.Queued(r.Context(), *res.QueueID)
		case res.Error != nil:
			tracker.Error(r.Context(), errors.New(*res.Error))
		default:
			// Defensive: queueMediaFile should always return either QueueID or Error.
			// Without this branch, the tracker would stay 'pending' forever and keep
			// being polled by the queue indicator.
			tracker.Error(r.Context(), fmt.Errorf("queueMediaFile returned without QueueID or Error"))
		}
		return res
	}

	takenAt, lat, lng, locationSource := extractExifData(data, ct)

	if takenAt == nil {
		return finaliseQueued(h.queueMediaFile(r, userID, filename, ct, data, "image_no_exif", nil))
	}
	queueMeta := mediaPhotoQueueMetadata(takenAt, lat, lng, locationSource, nil)

	matches, err := h.DB.FindActivitiesCoveringTime(r.Context(), userID, *takenAt)
	if err != nil {
		slog.Error("upload media: find activities by time failed", "reason", importdiag.LogReason(err))
		return finaliseQueued(h.queueMediaFile(r, userID, filename, ct, data, "image_ambiguous", queueMeta))
	}

	switch len(matches) {
	case 1:
		result := h.autoAssignPhoto(r, userID, filename, ct, data, matches[0], takenAt, lat, lng, locationSource)
		switch result.Status {
		case "assigned":
			if result.ActivityID != nil {
				tracker.Completed(r.Context(), *result.ActivityID)
			}
		case "duplicate":
			tracker.Skipped(r.Context(), "duplicate", result.ActivityID)
		case "skipped_limit_reached":
			tracker.Skipped(r.Context(), "limit_reached", result.ActivityID)
		case "storage_quota_exceeded", "error":
			if result.Error != nil {
				tracker.Error(r.Context(), errors.New(*result.Error))
			}
		}
		return result
	case 0:
		return finaliseQueued(h.queueMediaFile(r, userID, filename, ct, data, "image_ambiguous", queueMeta))
	default:
		candidateIDs := make([]string, len(matches))
		for i, m := range matches {
			candidateIDs[i] = m.ID
		}
		meta := mediaPhotoQueueMetadata(takenAt, lat, lng, locationSource, map[string]any{"candidate_ids": candidateIDs})
		return finaliseQueued(h.queueMediaFile(r, userID, filename, ct, data, "image_ambiguous", meta))
	}
}

// processMediaPDF handles a single PDF file in the media upload flow.
// PDFs always queue (no auto-classification yet); tracker is finalised to 'queued'.
func (h *Handler) processMediaPDF(r *http.Request, userID, filename, ct string, data []byte) mediaUploadResult {
	hash := fmt.Sprintf("%x", sha256.Sum256(data))
	sz := int64(len(data))
	tracker := h.DB.NewImportTracker(r.Context(), userID, "upload", filename, &sz, nil, model.ImportTypeDocument)
	tracker.SetFileHash(r.Context(), hash)

	res := h.queueMediaFile(r, userID, filename, ct, data, "pdf_untyped", nil)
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

// autoAssignPhoto assigns a photo through the shared activity-photo import pipeline.
func (h *Handler) autoAssignPhoto(
	r *http.Request,
	userID, filename, ct string,
	data []byte,
	match database.ActivityTimeMatch,
	takenAt *time.Time,
	lat, lng *float64,
	locationSource *string,
) mediaUploadResult {
	// Try track interpolation if no GPS in EXIF
	if lat == nil && takenAt != nil {
		lat, lng = h.interpolateFromTrack(r.Context(), match.ID, userID, *takenAt)
		if lat != nil {
			ls := "activity_track"
			locationSource = &ls
		}
	}

	if h.ImportService == nil {
		errMsg := "processing failed"
		return mediaUploadResult{Status: "error", Error: &errMsg}
	}

	locSrc := ""
	if locationSource != nil {
		locSrc = *locationSource
	}
	result, err := h.ImportService.ProcessPhotoWithOptions(r.Context(), userID, match.ID, data, importer.PhotoMetadata{
		OriginalFilename: filename,
		ContentType:      ct,
		TakenAt:          takenAt,
		Lat:              lat,
		Lng:              lng,
		LocationSource:   locSrc,
	}, importer.PhotoProcessOptions{
		EnforceActivityPhotoLimit: true,
	})
	if err != nil {
		if errors.Is(err, importer.ErrActivityPhotoLimitExceeded) {
			errMsg := "activity photo limit exceeded"
			errCode := codeActivityPhotoLimitReached
			return mediaUploadResult{
				Status:     "skipped_limit_reached",
				ActivityID: &match.ID,
				Error:      &errMsg,
				ErrorCode:  &errCode,
			}
		}
		if errors.Is(err, shadowfs.ErrQuotaExceeded) {
			errMsg := "storage quota exceeded"
			errCode := codeStorageQuotaExceeded
			return mediaUploadResult{Status: "storage_quota_exceeded", Error: &errMsg, ErrorCode: &errCode}
		}
		slog.Error("upload media: ProcessPhoto failed", "reason", importdiag.LogReason(err))
		errMsg := importdiag.SafeErrorReason(err)
		return mediaUploadResult{Status: "error", Error: &errMsg}
	}

	if result.Status == "duplicate_exact" || result.Status == "duplicate_phash" || result.Status == "replaced" {
		activityID := result.ActivityID
		if activityID == "" {
			activityID = match.ID
		}
		return mediaUploadResult{Status: "duplicate", ActivityID: &activityID}
	}

	activityID := match.ID
	return mediaUploadResult{
		Status:        "assigned",
		ActivityID:    &activityID,
		ActivityTitle: match.Title,
	}
}

func mediaPhotoQueueMetadata(takenAt *time.Time, lat, lng *float64, locationSource *string, extra map[string]any) map[string]any {
	meta := map[string]any{}
	if extra != nil {
		maps.Copy(meta, extra)
	}
	if takenAt != nil {
		meta["taken_at"] = takenAt.UTC().Format(time.RFC3339Nano)
	}
	if lat != nil {
		meta["lat"] = *lat
	}
	if lng != nil {
		meta["lng"] = *lng
	}
	if locationSource != nil && *locationSource != "" {
		meta["location_source"] = *locationSource
	}
	return meta
}

func detectUploadedMediaContentType(filename string, data []byte) string {
	sniff := data
	if len(sniff) > 512 {
		sniff = sniff[:512]
	}
	ct := http.DetectContentType(sniff)
	if ct == "application/octet-stream" || ct == "application/zip" {
		ct = contentTypeFromExtension(strings.ToLower(filename))
	}
	return ct
}

// queueMediaFile stores the file via ShadowFS and creates an import_queue entry for manual review.
func (h *Handler) queueMediaFile(
	r *http.Request,
	userID, filename, ct string,
	data []byte,
	queueType string,
	extraMeta map[string]any,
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

	meta := map[string]any{}
	if extraMeta != nil {
		maps.Copy(meta, extraMeta)
	}
	meta["file_store_id"] = queueFileID
	meta["storage_backend"] = rec.StorageBackend
	meta["storage_path"] = rec.StoragePath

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
