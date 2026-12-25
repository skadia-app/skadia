package handler

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/event"
	"github.com/skadia-app/skadia/services/api/internal/httpcache"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/importdiag"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
	"github.com/skadia-app/skadia/services/api/internal/storedfile"
)

// ListImportQueue handles GET /api/v1/import-queue
// Query param: status=pending|resolved|dismissed|all (default: pending)
func (h *Handler) ListImportQueue(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	status := r.URL.Query().Get("status")
	if status == "" {
		status = "pending"
	}

	response, err := h.importQueueReviews(r.Context(), userID, status)
	if httputil.HandleImportDBErr(w, r, err, "queue item not found") {
		return
	}
	httputil.WriteJSON(w, http.StatusOK, response)
}

// The owner needs filenames and assignment choices for manual review.
// Storage locations, EXIF data and arbitrary legacy metadata stay internal.
type importQueueReview struct {
	ID            string         `json:"id"`
	QueueType     string         `json:"item_type"`
	Status        string         `json:"status"`
	Filename      string         `json:"filename"`
	ContentType   string         `json:"content_type"`
	FileSizeBytes *int64         `json:"file_size,omitempty"`
	CreatedAt     time.Time      `json:"created_at"`
	ResolvedAt    *time.Time     `json:"resolved_at,omitempty"`
	Metadata      map[string]any `json:"metadata"`
	// Activity is the activity a sport conflict or duplicate is about, as far
	// as the user has it.
	Activity *model.ActivityPreview `json:"activity_summary,omitempty"`
	// Settled marks a sport conflict that would not be asked today, see
	// importer.SportQuestionsSettled.
	Settled bool `json:"settled,omitempty"`
}

func queueReview(item database.ImportQueueItem) importQueueReview {
	meta := make(map[string]any)
	switch item.QueueType {
	case "import_error":
		reason, _ := item.Metadata["error"].(string)
		meta["error"] = *importdiag.HistoryReason(&reason)
	case "duplicate":
		for _, key := range []string{"duplicate_of", "duplicate_of_title"} {
			if value, ok := item.Metadata[key].(string); ok {
				meta[key] = value
			}
		}
	case "sport_conflict":
		for _, key := range []string{"activity_id", "platform_source", "platform_sport", "platform_sub_type", "file_source", "file_sport", "file_sub_type"} {
			if value, ok := item.Metadata[key].(string); ok {
				meta[key] = value
			}
		}
		for _, key := range []string{"platform_is_electric", "platform_is_indoor", "platform_is_virtual", "file_is_electric", "file_is_indoor", "file_is_virtual"} {
			if value, ok := item.Metadata[key].(bool); ok {
				meta[key] = value
			}
		}
	case "image_ambiguous":
		ids, _ := item.Metadata["candidate_ids"].([]any)
		var candidateIDs []string
		for _, id := range ids {
			if value, ok := id.(string); ok {
				candidateIDs = append(candidateIDs, value)
			}
		}
		if len(candidateIDs) > 0 {
			meta["candidate_ids"] = candidateIDs
		}
		candidates, _ := item.Metadata["ambiguous_candidates"].([]any)
		var choices []map[string]string
		for _, raw := range candidates {
			candidate, _ := raw.(map[string]any)
			id, _ := candidate["activity_id"].(string)
			if id == "" {
				continue
			}
			title, _ := candidate["activity_title"].(string)
			startedAt, _ := candidate["started_at"].(string)
			choices = append(choices, map[string]string{"activity_id": id, "activity_title": title, "started_at": startedAt})
		}
		if len(choices) > 0 {
			meta["ambiguous_candidates"] = choices
		}
	}
	return importQueueReview{
		ID: item.ID, QueueType: item.QueueType, Status: item.Status, Filename: item.OriginalFilename,
		ContentType: item.ContentType, FileSizeBytes: item.FileSizeBytes,
		CreatedAt: item.CreatedAt, ResolvedAt: item.ResolvedAt, Metadata: meta,
	}
}

// CountImportQueue handles GET /api/v1/import-queue/count
func (h *Handler) CountImportQueue(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	count, err := h.DB.CountPendingImportQueue(r.Context(), userID)
	if httputil.HandleImportDBErr(w, r, err, "queue item not found") {
		return
	}
	httputil.WriteJSON(w, http.StatusOK, map[string]int{"count": count})
}

// PatchImportQueueItem handles PATCH /api/v1/import-queue/{id}
// Body: {"status": "resolved"|"dismissed"|"pending"}
func (h *Handler) PatchImportQueueItem(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")

	var req struct {
		Status string `json:"status"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.WriteProblem(w, http.StatusBadRequest, "Bad Request", "invalid JSON", "", "")
		return
	}
	if req.Status != "resolved" && req.Status != "dismissed" && req.Status != "pending" {
		httputil.WriteProblem(w, http.StatusBadRequest, "Bad Request", "invalid format", "", "")
		return
	}

	if req.Status == "resolved" {
		if err := h.DB.ResolveImportQueueItem(r.Context(), id, userID, ""); err != nil {
			slog.Error("resolve import queue item failed", "id", id, "reason", importdiag.LogReason(err))
			httputil.WriteProblem(w, http.StatusInternalServerError, "Internal Error", "database error", "", "")
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}

	var resolvedAt *time.Time
	if req.Status == "dismissed" {
		now := time.Now()
		resolvedAt = &now
	}

	if err := h.DB.UpdateImportQueueStatus(r.Context(), id, userID, req.Status, resolvedAt); err != nil {
		slog.Error("update import queue status failed", "id", id, "reason", importdiag.LogReason(err))
		httputil.WriteProblem(w, http.StatusInternalServerError, "Internal Error", "database error", "", "")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// DeleteImportQueueItem handles DELETE /api/v1/import-queue/{id}
func (h *Handler) DeleteImportQueueItem(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")

	// Capture ShadowFS file IDs before deleting the queue item; cleanup only
	// runs after the DB row is gone so a failed DB delete cannot leave a row
	// pointing at removed objects.
	var fileIDs []struct {
		metaKey string
		fileID  string
	}
	if h.ShadowFS != nil {
		item, itemErr := h.DB.GetImportQueueItem(r.Context(), id, userID)
		if itemErr == nil && item != nil && item.Metadata != nil {
			for _, metaKey := range []string{"file_store_id", "file_store_id_thumb"} {
				if fileID, ok := item.Metadata[metaKey].(string); ok && fileID != "" {
					fileIDs = append(fileIDs, struct {
						metaKey string
						fileID  string
					}{metaKey: metaKey, fileID: fileID})
				}
			}
		}
	}

	if err := h.DB.DeleteImportQueueItem(r.Context(), id, userID); err != nil {
		slog.Error("delete import queue item failed", "id", id, "reason", importdiag.LogReason(err))
		httputil.WriteProblem(w, http.StatusInternalServerError, "Internal Error", "database error", "", "")
		return
	}
	for _, entry := range fileIDs {
		if delErr := h.ShadowFS.Delete(r.Context(), userID, entry.fileID); delErr != nil {
			slog.Warn("delete import queue item: shadowfs delete failed", "queue_id", id, "file_id", entry.fileID, "meta_key", entry.metaKey, "reason", importdiag.LogReason(delErr))
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// AssignImportQueueItem handles POST /api/v1/import-queue/{id}/assign
// Assigns a queued photo to an activity via the ImportService pipeline.
// Body: {"activity_id": "uuid"}
func (h *Handler) AssignImportQueueItem(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")

	var req struct {
		ActivityID string `json:"activity_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.WriteProblem(w, http.StatusBadRequest, "Bad Request", "invalid JSON", "", "")
		return
	}
	if req.ActivityID == "" {
		httputil.WriteProblem(w, http.StatusBadRequest, "Bad Request", "invalid format", "", "")
		return
	}

	// Verify activity ownership before processing
	activity, err := h.DB.GetActivity(r.Context(), req.ActivityID)
	if err != nil || activity == nil || activity.UserID != userID {
		httputil.WriteProblem(w, http.StatusNotFound, "Not Found", "activity not found", "", "")
		return
	}

	result, err := h.ImportService.ResolveQueuedPhotoWithOptions(r.Context(), userID, id, req.ActivityID, importer.PhotoProcessOptions{
		EnforceActivityPhotoLimit: true,
	})
	if err != nil {
		if writeMediaUploadProblem(w, r, err) {
			return
		}
		slog.Error("assign queue item: ResolveQueuedPhoto failed", "id", id, "reason", importdiag.LogReason(err))
		httputil.WriteProblem(w, http.StatusInternalServerError, "Internal Error", importdiag.SafeErrorReason(err), "", "")
		return
	}

	httputil.WriteJSON(w, http.StatusCreated, result)
}

// ResolvePDFQueueItem handles POST /api/v1/import-queue/{id}/resolve-pdf.
// It turns a queued PDF into a gear document and resolves the linked import log.
func (h *Handler) ResolvePDFQueueItem(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")

	var req struct {
		DocType string `json:"doc_type"`
		GearID  string `json:"gear_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		httputil.WriteProblem(w, http.StatusBadRequest, "Bad Request", "invalid JSON", "", "")
		return
	}
	req.DocType = strings.TrimSpace(req.DocType)
	req.GearID = strings.TrimSpace(req.GearID)
	if req.DocType == "" {
		req.DocType = "other"
	}
	switch req.DocType {
	case "receipt", "invoice", "other":
	default:
		httputil.WriteProblem(w, http.StatusBadRequest, "Bad Request", "invalid format", "", "")
		return
	}
	if req.GearID == "" {
		httputil.WriteProblem(w, http.StatusBadRequest, "Bad Request", "invalid format", "", "")
		return
	}
	if err := h.DB.VerifyGearOwnership(r.Context(), req.GearID, userID); err != nil {
		httputil.WriteProblem(w, http.StatusNotFound, "Not Found", "gear not found", "", "")
		return
	}
	if h.ShadowFS == nil {
		httputil.WriteProblem(w, http.StatusNotFound, "Not Found", "file not found", "", "")
		return
	}

	item, err := h.DB.GetImportQueueItem(r.Context(), id, userID)
	if err != nil || item == nil {
		httputil.WriteProblem(w, http.StatusNotFound, "Not Found", "queue item not found", "", "")
		return
	}
	if item.QueueType != "pdf_untyped" {
		httputil.WriteProblem(w, http.StatusBadRequest, "Bad Request", "invalid format", "", "")
		return
	}
	if item.Status != "pending" {
		httputil.WriteProblem(w, http.StatusBadRequest, "Bad Request", "queue item is already resolved", "", "")
		return
	}
	queueFileID, ok := item.Metadata["file_store_id"].(string)
	if !ok || queueFileID == "" {
		httputil.WriteProblem(w, http.StatusNotFound, "Not Found", "file not found", "", "")
		return
	}

	rc, err := h.ShadowFS.Get(r.Context(), userID, queueFileID)
	if err != nil {
		slog.Error("resolve PDF queue item: ShadowFS.Get failed", "id", id, "file_id", queueFileID, "reason", importdiag.LogReason(err))
		httputil.WriteProblem(w, http.StatusInternalServerError, "Internal Error", importdiag.SafeErrorReason(err), "", "")
		return
	}
	data, readErr := io.ReadAll(rc)
	closeErr := rc.Close()
	if readErr != nil {
		httputil.WriteProblem(w, http.StatusInternalServerError, "Internal Error", importdiag.SafeErrorReason(readErr), "", "")
		return
	}
	if closeErr != nil {
		slog.Warn("resolve PDF queue item: close queued file failed", "id", id, "reason", importdiag.LogReason(closeErr))
	}

	hash := sha256.Sum256(data)
	hashStr := hex.EncodeToString(hash[:])
	if existing, dupErr := h.DB.GearDocumentByHashAndGear(r.Context(), userID, hashStr, req.GearID); dupErr != nil {
		slog.Error("resolve PDF queue item: duplicate check failed", "id", id, "reason", importdiag.LogReason(dupErr))
		httputil.WriteProblem(w, http.StatusInternalServerError, "Internal Error", "database error", "", "")
		return
	} else if existing != nil {
		if err := h.DB.ResolveImportQueueItem(r.Context(), id, userID, ""); err != nil {
			slog.Error("resolve PDF queue item: resolve duplicate queue failed", "id", id, "reason", importdiag.LogReason(err))
			httputil.WriteProblem(w, http.StatusInternalServerError, "Internal Error", "database error", "", "")
			return
		}
		if delErr := h.ShadowFS.Delete(r.Context(), userID, queueFileID); delErr != nil {
			slog.Warn("resolve PDF queue item: delete duplicate queued file failed", "id", id, "file_id", queueFileID, "reason", importdiag.LogReason(delErr))
		}
		httputil.WriteJSON(w, http.StatusOK, map[string]string{"status": "duplicate"})
		return
	}

	parentType := "gear"
	stored, err := h.ShadowFS.Put(r.Context(), shadowfs.FileEntry{
		UserID:            userID,
		FileType:          "document",
		ContentType:       item.ContentType,
		FileName:          item.OriginalFilename,
		SizeBytes:         int64(len(data)),
		FileHash:          hashStr,
		ParentType:        &parentType,
		ParentID:          &req.GearID,
		Tags:              map[string]string{"doc_type": req.DocType},
		QuotaCreditFileID: queueFileID,
	}, bytes.NewReader(data))
	if err != nil {
		slog.Error("resolve PDF queue item: ShadowFS.Put failed", "id", id, "reason", importdiag.LogReason(err))
		httputil.WriteProblem(w, http.StatusInternalServerError, "Internal Error", importdiag.SafeErrorReason(err), "", "")
		return
	}

	title := item.OriginalFilename
	shouldProcessDocument := h.DocumentUploadedPublisher != nil &&
		h.featureNotAvailableReasonWithContext(r.Context(), capabilities.KeyDocumentML) == ""
	doc := &model.GearDocument{
		UserID:           userID,
		GearID:           &req.GearID,
		DocType:          req.DocType,
		Title:            &title,
		OriginalFilename: item.OriginalFilename,
		ContentType:      item.ContentType,
		FileSizeBytes:    int64(len(data)),
		FileHash:         &hashStr,
		FileID:           &stored.ID,
	}
	if shouldProcessDocument {
		doc.ProcessingStatus = "pending"
	}
	result, err := h.DB.InsertGearDocument(r.Context(), doc)
	if err != nil {
		h.discardUploadedFile(r.Context(), userID, stored.ID)
		if gearDocumentTargetGone(err) {
			httputil.WriteProblem(w, http.StatusNotFound, "Not Found", "equipment not found", "", "")
			return
		}
		slog.Error("resolve PDF queue item: insert gear document failed", "id", id, "reason", importdiag.LogReason(err))
		httputil.WriteProblem(w, http.StatusInternalServerError, "Database error", "database error", "", "")
		return
	}

	var extractedText *string
	var isTextPDF bool
	if text := extractPDFText(r.Context(), data); text != "" {
		extractedText = &text
		isTextPDF = true
		var updateErr error
		if shouldProcessDocument {
			updateErr = h.DB.UpdateGearDocumentExtractedText(r.Context(), userID, result.ID, text)
		} else {
			updateErr = h.DB.UpdateGearDocumentText(r.Context(), userID, result.ID, text)
		}
		if updateErr != nil {
			slog.Warn("resolve PDF queue item: failed to update extracted text", "doc_id", result.ID, "reason", importdiag.LogReason(updateErr))
		} else {
			result.ExtractedText = &text
			if shouldProcessDocument {
				result.ProcessingStatus = "pending"
			} else {
				result.ProcessingStatus = "processed"
			}
		}
	}

	if err := h.DB.ResolveImportQueueItem(r.Context(), id, userID, ""); err != nil {
		if fileID, delDocErr := h.DB.DeleteGearDocument(r.Context(), result.ID, userID); delDocErr != nil {
			slog.Warn("resolve PDF queue item: cleanup gear document after queue failure failed", "doc_id", result.ID, "reason", importdiag.LogReason(delDocErr))
		} else if fileID != "" {
			if delFileErr := h.ShadowFS.Delete(r.Context(), userID, fileID); delFileErr != nil {
				slog.Warn("resolve PDF queue item: cleanup stored file after queue failure failed", "file_id", fileID, "reason", importdiag.LogReason(delFileErr))
			}
		}
		slog.Error("resolve PDF queue item: resolve queue failed", "id", id, "reason", importdiag.LogReason(err))
		httputil.WriteProblem(w, http.StatusInternalServerError, "Internal Error", "database error", "", "")
		return
	}

	if delErr := h.ShadowFS.Delete(r.Context(), userID, queueFileID); delErr != nil {
		slog.Warn("resolve PDF queue item: delete queued file failed", "id", id, "file_id", queueFileID, "reason", importdiag.LogReason(delErr))
	}
	if shouldProcessDocument {
		importMeta := directDocumentImportMetadata("gear_document", result.ID, stored.ID, "gear_id", req.GearID, req.DocType, item.ContentType, true)
		if isTextPDF && extractedText != nil {
			markDirectDocumentStep(importMeta, "text_extraction", "completed")
		}
		if importMetaBytes, marshalErr := json.Marshal(importMeta); marshalErr != nil {
			slog.Warn("resolve PDF queue item: marshal document import metadata failed", "doc_id", result.ID, "reason", importdiag.LogReason(marshalErr))
		} else if err := h.DB.SetQueuedDocumentImportProcessing(r.Context(), userID, id, importMetaBytes); err != nil {
			slog.Warn("resolve PDF queue item: failed to mark import log processing", "queue_id", id, "reason", importdiag.LogReason(err))
		}
		evt := event.DocumentUploadedEvent{
			DocID:          result.ID,
			GearID:         result.GearID,
			ComponentID:    result.ComponentID,
			UserID:         userID,
			ContentType:    result.ContentType,
			IsTextPDF:      isTextPDF,
			ExtractedText:  extractedText,
			FileID:         stored.ID,
			FileType:       stored.FileType,
			StorageBackend: stored.StorageBackend,
			StoragePath:    stored.StoragePath,
			SizeBytes:      stored.SizeBytes,
		}
		if err := h.DocumentUploadedPublisher.PublishDocumentUploaded(evt); err != nil {
			if statusErr := h.DB.UpdateGearDocumentProcessingStatus(r.Context(), userID, result.ID, "failed"); statusErr != nil {
				slog.Warn("resolve PDF queue item: failed to mark document event failure", "doc_id", result.ID, "reason", importdiag.LogReason(statusErr))
			}
			if logErr := h.DB.SetQueuedDocumentImportError(r.Context(), userID, id, importdiag.SafeErrorReason(err)); logErr != nil {
				slog.Warn("resolve PDF queue item: failed to mark import log event failure", "queue_id", id, "reason", importdiag.LogReason(logErr))
			}
			slog.Warn("resolve PDF queue item: failed to publish document uploaded event", "reason", importdiag.LogReason(err))
		}
	}

	httputil.WriteJSON(w, http.StatusCreated, result)
}

// GetImportQueueItemThumb handles GET /api/v1/import-queue/{id}/thumb
// Returns the thumbnail image for a queued item stored in ShadowFS or S3.
func (h *Handler) GetImportQueueItemThumb(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")

	item, err := h.DB.GetImportQueueItem(r.Context(), id, userID)
	if err != nil || item == nil {
		httputil.WriteProblem(w, http.StatusNotFound, "Not Found", "queue item not found", "", "")
		return
	}

	// ShadowFS path: serve thumbnail from ShadowFS when file_store_id_thumb is set.
	if h.ShadowFS != nil {
		if thumbFileID, hasThumb := item.Metadata["file_store_id_thumb"].(string); hasThumb && thumbFileID != "" {
			rc, getErr := h.ShadowFS.Get(r.Context(), userID, thumbFileID)
			if getErr != nil {
				slog.Error("get queue item thumb: ShadowFS.Get failed", "id", id, "file_id", thumbFileID, "reason", importdiag.LogReason(getErr))
				httputil.WriteProblem(w, http.StatusInternalServerError, "Internal Error", importdiag.SafeErrorReason(getErr), "", "")
				return
			}
			defer rc.Close()
			storedfile.SetServeHeaders(w.Header(), "image/jpeg", "")
			httpcache.Set(w.Header(), httpcache.PrivateMaxAge(time.Hour))
			w.WriteHeader(http.StatusOK)
			_, _ = io.Copy(w, rc)
			return
		}
		// ShadowFS active but no thumb — check if there is at least the main file to serve as thumb.
		if mainFileID, hasMain := item.Metadata["file_store_id"].(string); hasMain && mainFileID != "" {
			rc, getErr := h.ShadowFS.Get(r.Context(), userID, mainFileID)
			if getErr != nil {
				slog.Error("get queue item thumb: ShadowFS.Get (main) failed", "id", id, "file_id", mainFileID, "reason", importdiag.LogReason(getErr))
				httputil.WriteProblem(w, http.StatusInternalServerError, "Internal Error", importdiag.SafeErrorReason(getErr), "", "")
				return
			}
			defer rc.Close()
			serveImportQueueOriginalHeaders(w, item)
			w.WriteHeader(http.StatusOK)
			_, _ = io.Copy(w, rc)
			return
		}
	}

	// No thumbnail available.
	httputil.WriteProblem(w, http.StatusNotFound, "Not Found", "file not found", "", "")
}

// GetImportQueueItemPreview handles GET /api/v1/import-queue/{id}/preview
// It streams the queued original file for manual review, falling back to the thumbnail.
func (h *Handler) GetImportQueueItemPreview(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")

	item, err := h.DB.GetImportQueueItem(r.Context(), id, userID)
	if err != nil || item == nil {
		httputil.WriteProblem(w, http.StatusNotFound, "Not Found", "queue item not found", "", "")
		return
	}
	if h.ShadowFS == nil {
		httputil.WriteProblem(w, http.StatusNotFound, "Not Found", "file not found", "", "")
		return
	}

	if mainFileID, hasMain := item.Metadata["file_store_id"].(string); hasMain && mainFileID != "" {
		rc, getErr := h.ShadowFS.Get(r.Context(), userID, mainFileID)
		if getErr != nil {
			slog.Warn("get queue item preview: original unavailable, falling back to thumbnail", "id", id, "file_id", mainFileID, "reason", importdiag.LogReason(getErr))
		} else {
			defer rc.Close()
			serveImportQueueOriginalHeaders(w, item)
			w.WriteHeader(http.StatusOK)
			_, _ = io.Copy(w, rc)
			return
		}
	}

	if thumbFileID, hasThumb := item.Metadata["file_store_id_thumb"].(string); hasThumb && thumbFileID != "" {
		rc, getErr := h.ShadowFS.Get(r.Context(), userID, thumbFileID)
		if getErr != nil {
			slog.Error("get queue item preview: ShadowFS.Get thumb failed", "id", id, "file_id", thumbFileID, "reason", importdiag.LogReason(getErr))
			httputil.WriteProblem(w, http.StatusInternalServerError, "Internal Error", importdiag.SafeErrorReason(getErr), "", "")
			return
		}
		defer rc.Close()
		storedfile.SetServeHeaders(w.Header(), "image/jpeg", "")
		httpcache.Set(w.Header(), httpcache.PrivateMaxAge(time.Hour))
		w.WriteHeader(http.StatusOK)
		_, _ = io.Copy(w, rc)
		return
	}

	httputil.WriteProblem(w, http.StatusNotFound, "Not Found", "file not found", "", "")
}

// serveImportQueueOriginalHeaders sets the response headers for a queued
// original file. Queue items without a recorded type are photos (legacy
// default image/jpeg); the stored type passes the stored-file policy.
func serveImportQueueOriginalHeaders(w http.ResponseWriter, item *database.ImportQueueItem) {
	ct := item.ContentType
	if ct == "" {
		ct = "image/jpeg"
	}
	storedfile.SetServeHeaders(w.Header(), ct, item.OriginalFilename)
	httpcache.Set(w.Header(), httpcache.PrivateMaxAge(time.Hour))
}
