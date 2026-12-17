package handler

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	_ "golang.org/x/image/bmp"
	_ "golang.org/x/image/tiff"
	_ "golang.org/x/image/webp"

	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/event"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
	"github.com/skadia-app/skadia/services/api/internal/storedfile"
)

// --- Gear Documents ---

// docUploadConfig holds the caller-specific parameters for processDocumentUpload.
type docUploadConfig struct {
	// parentType is the ShadowFS parent type string ("gear" or "gear_component").
	parentType string
	// parentID is the gear or component UUID.
	parentID string
	// logPrefix is used in slog messages (e.g. "gear document", "component document").
	logPrefix string
	// readDocType controls whether doc_type is read from the form value (gear) or
	// derived solely from the content type (component).
	readDocType bool
	// buildDoc returns a GearDocument with the caller-specific foreign-key field set.
	buildDoc func(userID, docType string, titlePtr *string, filename, contentType string, size int64, hashStr string) *model.GearDocument
	// dupCheck returns (exists, error) for the caller-specific duplicate query.
	dupCheck func(userID, hashStr string) (bool, error)
	// extractPDF enables PDF text extraction + DB update.
	extractPDF bool
	// publishEvent enables the NATS DocumentUploaded event.
	publishEvent bool
}

// processDocumentUpload implements the shared multipart upload pipeline used by
// UploadGearDocument and UploadComponentDocument. It writes the HTTP response
// directly and returns false on any error so callers can return immediately.
func (h *Handler) processDocumentUpload(w http.ResponseWriter, r *http.Request, userID string, cfg docUploadConfig) {
	// Limit to 30MB
	r.Body = http.MaxBytesReader(w, r.Body, 30<<20)
	if err := r.ParseMultipartForm(30 << 20); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "File too large", "Maximum file size is 30MB", r.URL.Path)
		return
	}

	file, header, err := r.FormFile("file")
	if err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Missing file", "No file provided", r.URL.Path)
		return
	}
	defer file.Close()

	data, err := io.ReadAll(file)
	if err != nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Read error", "Failed to read file", r.URL.Path)
		return
	}

	contentType := storedfile.ClassifyDocument(header.Header.Get("Content-Type"), data)
	if !storedfile.IsDocumentContentType(contentType) {
		httputil.WriteError(w, http.StatusBadRequest, "Invalid file type", "Allowed: JPEG, PNG, WebP, GIF, TIFF, BMP, PDF", r.URL.Path)
		return
	}

	// Check pixel dimensions for images (max 200 megapixels)
	if strings.HasPrefix(contentType, "image/") {
		cfg2, _, decErr := image.DecodeConfig(bytes.NewReader(data))
		if decErr == nil && cfg2.Width > 0 && cfg2.Height > 0 {
			if int64(cfg2.Width)*int64(cfg2.Height) > 200_000_000 {
				httputil.WriteError(w, http.StatusBadRequest, "Image too large", "Maximum 200 megapixels per image", r.URL.Path)
				return
			}
		}
	}

	// SHA256 hash
	hash := sha256.Sum256(data)
	hashStr := hex.EncodeToString(hash[:])

	var docType string
	if cfg.readDocType {
		docType = r.FormValue("doc_type")
	}
	if docType == "" {
		if strings.HasPrefix(contentType, "image/") {
			docType = "photo"
		} else {
			docType = "other"
		}
	}

	importType := model.ImportTypeDocument
	if strings.HasPrefix(contentType, "image/") {
		importType = model.ImportTypePhoto
	}
	shouldProcessDocument := cfg.extractPDF && cfg.publishEvent && contentType == "application/pdf" && h.DocumentUploadedPublisher != nil &&
		h.featureNotAvailableReasonWithContext(r.Context(), capabilities.KeyDocumentML) == ""
	parentMetaKey := "gear_id"
	if cfg.parentType == "gear_component" {
		parentMetaKey = "component_id"
	}
	tracker := directUploadTracker(r.Context(), h.DB, userID, header.Filename, int64(len(data)), importType, hashStr, map[string]any{
		"target_type":  cfg.parentType + "_document",
		parentMetaKey:  cfg.parentID,
		"doc_type":     docType,
		"content_type": contentType,
		"steps":        []directImportStep{{Key: "upload", Label: "Upload", Status: "pending"}},
	})

	// Duplikat-Prüfung (per gear/component, not global — same file allowed on different items)
	if exists, err := cfg.dupCheck(userID, hashStr); err == nil && exists {
		tracker.Skipped(r.Context(), "duplicate", nil)
		httputil.WriteJSON(w, http.StatusOK, map[string]string{"status": "duplicate"})
		return
	}

	// Determine file extension
	ext := filepath.Ext(header.Filename)
	if ext == "" {
		switch contentType {
		case "image/jpeg":
			ext = ".jpg"
		case "image/png":
			ext = ".png"
		case "image/webp":
			ext = ".webp"
		case "image/gif":
			ext = ".gif"
		case "image/tiff":
			ext = ".tiff"
		case "image/bmp":
			ext = ".bmp"
		case "application/pdf":
			ext = ".pdf"
		}
	}
	_ = ext // computed for potential future use (e.g. forced filename)

	title := r.FormValue("title")
	var titlePtr *string
	if title != "" {
		titlePtr = &title
	}

	var documentDatePtr *string
	if documentDate := strings.TrimSpace(r.FormValue("document_date")); documentDate != "" {
		documentDatePtr = &documentDate
	}
	var documentAmountPtr *float64
	if amountValue := strings.TrimSpace(r.FormValue("document_amount")); amountValue != "" {
		amount, parseErr := strconv.ParseFloat(amountValue, 64)
		if parseErr != nil || amount < 0 {
			err := fmt.Errorf("document_amount must be a non-negative number")
			tracker.Error(r.Context(), err)
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", err.Error(), r.URL.Path)
			return
		}
		documentAmountPtr = &amount
	}
	var documentCurrencyPtr *string
	if currency := strings.TrimSpace(r.FormValue("document_currency")); currency != "" {
		documentCurrencyPtr = &currency
	}

	// Upload to ShadowFS — images go to media/, everything else to documents/.
	fileType := "document"
	if strings.HasPrefix(contentType, "image/") {
		fileType = "media"
	}
	var storedFileID string
	var storedFileType string
	var storedStorageBackend string
	var storedStoragePath string
	var storedSizeBytes int64
	if h.ShadowFS != nil {
		rec, putErr := h.ShadowFS.Put(r.Context(), shadowfs.FileEntry{
			UserID:      userID,
			FileType:    fileType,
			ContentType: contentType,
			FileName:    header.Filename,
			SizeBytes:   int64(len(data)),
			FileHash:    hashStr,
			ParentType:  &cfg.parentType,
			ParentID:    &cfg.parentID,
			Tags: map[string]string{
				"doc_type": docType,
			},
		}, bytes.NewReader(data))
		if putErr != nil {
			tracker.Error(r.Context(), putErr)
			slog.Error(cfg.logPrefix+": shadowfs put failed", "error", putErr)
			httputil.WriteError(w, http.StatusInternalServerError, "Upload failed", "Failed to store file", r.URL.Path)
			return
		}
		storedFileID = rec.ID
		storedFileType = rec.FileType
		storedStorageBackend = rec.StorageBackend
		storedStoragePath = rec.StoragePath
		storedSizeBytes = rec.SizeBytes
	}

	doc := cfg.buildDoc(userID, docType, titlePtr, header.Filename, contentType, int64(len(data)), hashStr)
	if shouldProcessDocument {
		doc.ProcessingStatus = "pending"
	} else {
		doc.ProcessingStatus = "idle"
	}
	doc.DocumentDate = documentDatePtr
	doc.DocumentAmount = documentAmountPtr
	doc.DocumentCurrency = documentCurrencyPtr

	result, err := h.DB.InsertGearDocument(r.Context(), doc)
	if err != nil {
		tracker.Error(r.Context(), err)
		// Clean up the already-stored file to avoid orphans.
		if storedFileID != "" && h.ShadowFS != nil {
			if delErr := h.ShadowFS.Delete(r.Context(), userID, storedFileID); delErr != nil {
				slog.Warn(cfg.logPrefix+": shadowfs cleanup after db failure failed",
					"file_id", storedFileID, "error", delErr)
			}
		}
		slog.Error("insert "+cfg.logPrefix+" failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Database error", "Failed to save document", r.URL.Path)
		return
	}

	// Persist the ShadowFS file_id on the row.
	if storedFileID != "" {
		if setErr := h.DB.UpdateGearDocumentFileID(r.Context(), result.ID, storedFileID); setErr != nil {
			tracker.Error(r.Context(), setErr)
			if _, delDocErr := h.DB.DeleteGearDocument(r.Context(), result.ID, userID); delDocErr != nil {
				slog.Warn(cfg.logPrefix+": cleanup document row after file link failure failed",
					"doc_id", result.ID, "error", delDocErr)
			}
			if h.ShadowFS != nil {
				if delErr := h.ShadowFS.Delete(r.Context(), userID, storedFileID); delErr != nil {
					slog.Warn(cfg.logPrefix+": shadowfs cleanup after file link failure failed",
						"file_id", storedFileID, "error", delErr)
				}
			}
			slog.Error(cfg.logPrefix+": failed to set file_id", "doc_id", result.ID, "file_id", storedFileID, "error", setErr)
			httputil.WriteError(w, http.StatusInternalServerError, "Database error", "Failed to save document", r.URL.Path)
			return
		} else {
			result.FileID = &storedFileID
		}
	}

	metadata := directDocumentImportMetadata(cfg.parentType+"_document", result.ID, storedFileID, parentMetaKey, cfg.parentID, docType, contentType, shouldProcessDocument)

	// PDF text extraction via pdfcpu (best-effort)
	var extractedText *string
	var isTextPDF bool
	if cfg.extractPDF && contentType == "application/pdf" {
		if text := extractPDFText(r.Context(), data); text != "" {
			extractedText = &text
			isTextPDF = true
			var err error
			if shouldProcessDocument {
				err = h.DB.UpdateGearDocumentExtractedText(r.Context(), userID, result.ID, text)
			} else {
				err = h.DB.UpdateGearDocumentText(r.Context(), userID, result.ID, text)
			}
			if err != nil {
				slog.Warn("failed to update extracted text", "doc_id", result.ID, "error", err)
			} else {
				result.ExtractedText = &text
				if shouldProcessDocument {
					markDirectDocumentStep(metadata, "text_extraction", "completed")
				} else {
					result.ProcessingStatus = "processed"
				}
			}
		}
	}

	// Document event (graceful - no error if unavailable)
	if shouldProcessDocument {
		evt := event.DocumentUploadedEvent{
			DocID:          result.ID,
			GearID:         result.GearID,
			ComponentID:    result.ComponentID,
			UserID:         userID,
			ContentType:    result.ContentType,
			IsTextPDF:      isTextPDF,
			ExtractedText:  extractedText,
			FileID:         storedFileID,
			FileType:       storedFileType,
			StorageBackend: storedStorageBackend,
			StoragePath:    storedStoragePath,
			SizeBytes:      storedSizeBytes,
		}
		setDirectImportMetadata(r.Context(), tracker, metadata)
		tracker.Processing(r.Context())
		if err := h.DocumentUploadedPublisher.PublishDocumentUploaded(evt); err != nil {
			if statusErr := h.DB.UpdateGearDocumentProcessingStatus(r.Context(), userID, result.ID, "failed"); statusErr != nil {
				slog.Warn("failed to mark document upload event failure", "doc_id", result.ID, "error", statusErr)
			} else {
				result.ProcessingStatus = "failed"
			}
			failPendingDirectDocumentSteps(metadata)
			metadata["document_processing"] = map[string]any{
				"status": "failed",
				"reason": "publish_failed",
			}
			setDirectImportMetadata(r.Context(), tracker, metadata)
			tracker.Completed(r.Context(), "")
			slog.Warn("failed to publish document uploaded event", "error", err)
		}
	} else {
		setDirectImportMetadata(r.Context(), tracker, metadata)
		tracker.Completed(r.Context(), "")
	}

	httputil.WriteJSON(w, http.StatusCreated, result)
}

func (h *Handler) UploadGearDocument(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	gearID := chi.URLParam(r, "id")
	if err := h.DB.VerifyGearOwnership(r.Context(), gearID, userID); err != nil {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "gear not found", r.URL.Path)
		return
	}

	h.processDocumentUpload(w, r, userID, docUploadConfig{
		parentType:   "gear",
		parentID:     gearID,
		logPrefix:    "gear document",
		readDocType:  true,
		extractPDF:   true,
		publishEvent: true,
		dupCheck: func(uid, hash string) (bool, error) {
			return h.DB.GearDocumentExistsByHashAndGear(r.Context(), uid, hash, gearID)
		},
		buildDoc: func(uid, docType string, titlePtr *string, filename, contentType string, size int64, hashStr string) *model.GearDocument {
			return &model.GearDocument{
				UserID:           uid,
				GearID:           &gearID,
				DocType:          docType,
				Title:            titlePtr,
				OriginalFilename: filename,
				ContentType:      contentType,
				FileSizeBytes:    size,
				FileHash:         &hashStr,
			}
		},
	})
}

// UploadComponentDocument uploads a photo/document for a specific gear component.
func (h *Handler) UploadComponentDocument(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	componentID := chi.URLParam(r, "id")
	if err := h.DB.VerifyComponentOwnership(r.Context(), componentID, userID); err != nil {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "component not found", r.URL.Path)
		return
	}

	h.processDocumentUpload(w, r, userID, docUploadConfig{
		parentType:   "gear_component",
		parentID:     componentID,
		logPrefix:    "component document",
		readDocType:  false,
		extractPDF:   false,
		publishEvent: false,
		dupCheck: func(uid, hash string) (bool, error) {
			return h.DB.GearDocumentExistsByHashAndComponent(r.Context(), uid, hash, componentID)
		},
		buildDoc: func(uid, docType string, titlePtr *string, filename, contentType string, size int64, hashStr string) *model.GearDocument {
			return &model.GearDocument{
				UserID:           uid,
				ComponentID:      &componentID,
				DocType:          docType,
				Title:            titlePtr,
				OriginalFilename: filename,
				ContentType:      contentType,
				FileSizeBytes:    size,
				FileHash:         &hashStr,
			}
		},
	})
}
