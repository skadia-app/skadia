package handler

import (
	"io"
	"log/slog"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/httpcache"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/imageutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/storedfile"
)

func (h *Handler) ListGearDocuments(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	gearID := chi.URLParam(r, "id")
	if err := h.DB.VerifyGearOwnership(r.Context(), gearID, userID); err != nil {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "gear not found", r.URL.Path)
		return
	}

	docs, err := h.DB.ListGearDocuments(r.Context(), gearID)
	if err != nil {
		slog.Error("list gear documents failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Database error", "Failed to list documents", r.URL.Path)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, docs)
}

// ListComponentDocuments returns all documents for a gear component.
func (h *Handler) ListComponentDocuments(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	componentID := chi.URLParam(r, "id")
	if !h.requireOwnComponent(w, r, componentID, userID) {
		return
	}

	docs, err := h.DB.ListComponentDocuments(r.Context(), componentID)
	if err != nil {
		slog.Error("list component documents failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Database error", "Failed to list documents", r.URL.Path)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, docs)
}

func (h *Handler) DeleteGearDocument(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	docID := chi.URLParam(r, "docId")
	if err := h.DB.VerifyGearDocumentOwnership(r.Context(), docID, userID); err != nil {
		httputil.WriteError(w, http.StatusNotFound, "Not found", "Document not found", r.URL.Path)
		return
	}

	fileID, err := h.DB.DeleteGearDocument(r.Context(), docID, userID)
	if err != nil {
		slog.Error("delete gear document failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Database error", "Failed to delete document", r.URL.Path)
		return
	}

	if fileID != "" {
		h.cleanupUnreferencedFiles(r.Context(), userID, []string{fileID})
	}
	w.WriteHeader(http.StatusNoContent)
}

// requestedGearDocument loads the document named in the address if it belongs to
// the user and has a file, and answers the request otherwise.
func (h *Handler) requestedGearDocument(w http.ResponseWriter, r *http.Request) (userID string, doc *model.GearDocument, ok bool) {
	userID, ok = httputil.RequireUserID(w, r)
	if !ok {
		return "", nil, false
	}
	docID := chi.URLParam(r, "docId")
	if err := h.DB.VerifyGearDocumentOwnership(r.Context(), docID, userID); err != nil {
		httputil.WriteError(w, http.StatusNotFound, "Not found", "Document not found", r.URL.Path)
		return "", nil, false
	}

	doc, err := h.DB.GetGearDocument(r.Context(), docID)
	if err != nil {
		slog.Error("get gear document failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Database error", "Failed to get document", r.URL.Path)
		return "", nil, false
	}
	if doc == nil {
		httputil.WriteError(w, http.StatusNotFound, "Not found", "Document not found", r.URL.Path)
		return "", nil, false
	}
	if h.ShadowFS == nil || doc.FileID == nil || *doc.FileID == "" {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "file not available", r.URL.Path)
		return "", nil, false
	}
	return userID, doc, true
}

// DownloadGearDocument handles GET /api/v1/gear/documents/{docId}/download.
func (h *Handler) DownloadGearDocument(w http.ResponseWriter, r *http.Request) {
	userID, doc, ok := h.requestedGearDocument(w, r)
	if !ok {
		return
	}
	rc, getErr := h.ShadowFS.Get(r.Context(), userID, *doc.FileID)
	if getErr != nil {
		slog.Error("shadowfs get failed", "file_id", *doc.FileID, "error", getErr)
		httputil.WriteError(w, http.StatusInternalServerError, "Download failed", "Failed to retrieve file", r.URL.Path)
		return
	}
	defer rc.Close()
	storedfile.SetServeHeaders(w.Header(), doc.ContentType, doc.OriginalFilename)
	httpcache.Set(w.Header(), httpcache.NoStore)
	io.Copy(w, rc) //nolint:errcheck
}

// StreamGearDocumentThumb handles GET /api/v1/gear/documents/{docId}/thumb.
func (h *Handler) StreamGearDocumentThumb(w http.ResponseWriter, r *http.Request) {
	h.streamGearDocumentImage(w, r, imageutil.Thumbnail)
}

// StreamGearDocumentCard handles GET /api/v1/gear/documents/{docId}/card.
func (h *Handler) StreamGearDocumentCard(w http.ResponseWriter, r *http.Request) {
	h.streamGearDocumentImage(w, r, imageutil.Card)
}

func (h *Handler) streamGearDocumentImage(w http.ResponseWriter, r *http.Request, size imageutil.Rendition) {
	userID, doc, ok := h.requestedGearDocument(w, r)
	if !ok {
		return
	}
	if !strings.HasPrefix(doc.ContentType, "image/") {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "document is not an image", r.URL.Path)
		return
	}
	h.serveImageCopy(w, r, userID, storedImage{fileID: *doc.FileID, contentType: doc.ContentType, fileName: doc.OriginalFilename}, size)
}
