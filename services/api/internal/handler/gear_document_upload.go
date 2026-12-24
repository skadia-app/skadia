package handler

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgconn"
	_ "golang.org/x/image/bmp"
	_ "golang.org/x/image/tiff"
	_ "golang.org/x/image/webp"

	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/currencies"
	"github.com/skadia-app/skadia/services/api/internal/database"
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
	// link is a document that names only the item it belongs to.
	link model.GearDocument
	// findDuplicate returns the document of the same item with the same content, or nil.
	findDuplicate func(userID, hashStr string) (*model.GearDocument, error)
	// process takes the doc_type from the form, and extracts and processes the
	// text of a PDF. Without it the doc_type follows the content type.
	process bool
}

// maxDocumentAmount is the largest amount the document_amount column holds.
const maxDocumentAmount = 99_999_999.99

// discardUploadedFile removes the file of a document that was not saved.
// Storage may share one file between documents of the same content, so a file
// that another record uses stays.
func (h *Handler) discardUploadedFile(ctx context.Context, userID, fileID string) {
	if fileID != "" && h.ShadowFS != nil {
		h.cleanupUnreferencedFiles(ctx, userID, []string{fileID})
	}
}

// gearDocumentTargetGone reports that the item of a document was deleted or
// merged into another one while its file was uploaded.
func gearDocumentTargetGone(err error) bool {
	pgErr, ok := errors.AsType[*pgconn.PgError](err)
	return errors.Is(err, database.ErrGearNotFound) || errors.Is(err, database.ErrComponentNotFound) ||
		errors.Is(err, database.ErrServiceEventNotFound) || ok && pgErr.Code == "23503"
}

// maxDocumentBytes is the largest file of a gear document. The upload dialog
// states the same limit (MAX_DOCUMENT_BYTES).
const maxDocumentBytes = 30 << 20

// documentUploadTime is how long a document may take to arrive. The general
// limit of the server is too short for a large one on a slow line.
const documentUploadTime = 5 * time.Minute

// processDocumentUpload implements the shared multipart upload pipeline used by
// UploadGearDocument and UploadComponentDocument. It writes the HTTP response
// directly and returns false on any error so callers can return immediately.
func (h *Handler) processDocumentUpload(w http.ResponseWriter, r *http.Request, userID string, cfg docUploadConfig) {
	// The form around the file must not take from the size allowed for the file.
	r.Body = http.MaxBytesReader(w, r.Body, maxDocumentBytes+1<<20)
	if err := http.NewResponseController(w).SetReadDeadline(time.Now().Add(documentUploadTime)); err != nil {
		slog.Warn("extend document upload time failed", "error", err)
	}
	if err := r.ParseMultipartForm(maxDocumentBytes); err != nil {
		if _, tooLarge := errors.AsType[*http.MaxBytesError](err); !tooLarge {
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "The upload is incomplete or unreadable", r.URL.Path)
			return
		}
		httputil.WriteError(w, http.StatusBadRequest, "File too large", "Maximum file size is 30MB", r.URL.Path)
		return
	}

	// The file is here; its processing must not be cut off by the same limit.
	_ = http.NewResponseController(w).SetReadDeadline(time.Time{})

	file, header, err := r.FormFile("file")
	if err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Missing file", "No file provided", r.URL.Path)
		return
	}
	defer file.Close()
	if header.Size > maxDocumentBytes {
		httputil.WriteError(w, http.StatusBadRequest, "File too large", "Maximum file size is 30MB", r.URL.Path)
		return
	}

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
	if cfg.process {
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
	shouldProcessDocument := cfg.process && contentType == "application/pdf" && h.DocumentUploadedPublisher != nil &&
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
	// The answer names the document already there, so that callers can use it like a new one.
	if existing, err := cfg.findDuplicate(userID, hashStr); err == nil && existing != nil {
		tracker.Skipped(r.Context(), "duplicate", nil)
		httputil.WriteJSON(w, http.StatusOK, struct {
			*model.GearDocument
			Status string `json:"status"`
		}{existing, "duplicate"})
		return
	}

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
		// ParseFloat also accepts "NaN", which is neither below nor above a limit.
		if parseErr != nil || !(amount >= 0 && amount <= maxDocumentAmount) {
			err := fmt.Errorf("document_amount must be a number from 0 to %.2f", maxDocumentAmount)
			tracker.Error(r.Context(), err)
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", err.Error(), r.URL.Path)
			return
		}
		documentAmountPtr = &amount
	}
	var documentCurrencyPtr *string
	if currency := strings.ToUpper(strings.TrimSpace(r.FormValue("document_currency"))); currency != "" {
		if !currencies.Known(currency) {
			err := fmt.Errorf("document_currency must be an ISO 4217 currency code")
			tracker.Error(r.Context(), err)
			httputil.WriteError(w, http.StatusBadRequest, "Bad Request", err.Error(), r.URL.Path)
			return
		}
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

	doc := cfg.link
	doc.UserID = userID
	doc.DocType = docType
	doc.Title = titlePtr
	doc.OriginalFilename = header.Filename
	doc.ContentType = contentType
	doc.FileSizeBytes = int64(len(data))
	doc.FileHash = &hashStr
	if shouldProcessDocument {
		doc.ProcessingStatus = "pending"
	} else {
		doc.ProcessingStatus = "idle"
	}
	doc.DocumentDate = documentDatePtr
	doc.DocumentAmount = documentAmountPtr
	doc.DocumentCurrency = documentCurrencyPtr

	result, err := h.DB.InsertGearDocument(r.Context(), &doc)
	if err != nil {
		tracker.Error(r.Context(), err)
		h.discardUploadedFile(r.Context(), userID, storedFileID)
		if gearDocumentTargetGone(err) {
			httputil.WriteError(w, http.StatusNotFound, "Not Found", "equipment not found", r.URL.Path)
			return
		}
		slog.Error("insert "+cfg.logPrefix+" failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Database error", "Failed to save document", r.URL.Path)
		return
	}

	// Persist the ShadowFS file_id on the row.
	if storedFileID != "" {
		if setErr := h.DB.UpdateGearDocumentFileID(r.Context(), result.ID, storedFileID); setErr != nil {
			tracker.Error(r.Context(), setErr)
			if _, delDocErr := h.DB.DeleteGearDocument(context.WithoutCancel(r.Context()), result.ID, userID); delDocErr != nil {
				slog.Warn(cfg.logPrefix+": cleanup document row after file link failure failed",
					"doc_id", result.ID, "error", delDocErr)
			}
			h.discardUploadedFile(r.Context(), userID, storedFileID)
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
	if cfg.process && contentType == "application/pdf" {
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
		parentType: "gear",
		parentID:   gearID,
		logPrefix:  "gear document",
		link:       model.GearDocument{GearID: &gearID},
		process:    true,
		findDuplicate: func(uid, hash string) (*model.GearDocument, error) {
			return h.DB.GearDocumentByHashAndGear(r.Context(), uid, hash, gearID)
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
	if !h.requireOwnComponent(w, r, componentID, userID) {
		return
	}

	h.processDocumentUpload(w, r, userID, docUploadConfig{
		parentType: "gear_component",
		parentID:   componentID,
		logPrefix:  "component document",
		link:       model.GearDocument{ComponentID: &componentID},
		findDuplicate: func(uid, hash string) (*model.GearDocument, error) {
			return h.DB.GearDocumentByHashAndComponent(r.Context(), uid, hash, componentID)
		},
	})
}
