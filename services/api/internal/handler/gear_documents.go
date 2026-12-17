package handler

import (
	"io"
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/httputil"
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
	if err := h.DB.VerifyComponentOwnership(r.Context(), componentID, userID); err != nil {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "component not found", r.URL.Path)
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

	// Delete from ShadowFS (best-effort).
	if h.ShadowFS != nil && fileID != "" {
		if delErr := h.ShadowFS.Delete(r.Context(), userID, fileID); delErr != nil {
			slog.Error("shadowfs delete failed", "file_id", fileID, "error", delErr)
		}
	}

	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) DownloadGearDocument(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	docID := chi.URLParam(r, "docId")
	if err := h.DB.VerifyGearDocumentOwnership(r.Context(), docID, userID); err != nil {
		httputil.WriteError(w, http.StatusNotFound, "Not found", "Document not found", r.URL.Path)
		return
	}

	doc, err := h.DB.GetGearDocument(r.Context(), docID)
	if err != nil {
		slog.Error("get gear document failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Database error", "Failed to get document", r.URL.Path)
		return
	}
	if doc == nil {
		httputil.WriteError(w, http.StatusNotFound, "Not found", "Document not found", r.URL.Path)
		return
	}

	// Serve from ShadowFS.
	if h.ShadowFS != nil && doc.FileID != nil && *doc.FileID != "" {
		rc, getErr := h.ShadowFS.Get(r.Context(), userID, *doc.FileID)
		if getErr != nil {
			slog.Error("shadowfs get failed", "file_id", *doc.FileID, "error", getErr)
			httputil.WriteError(w, http.StatusInternalServerError, "Download failed", "Failed to retrieve file", r.URL.Path)
			return
		}
		defer rc.Close()
		storedfile.SetServeHeaders(w.Header(), doc.ContentType, doc.OriginalFilename)
		w.Header().Set("Cache-Control", "private, max-age=86400")
		io.Copy(w, rc) //nolint:errcheck
		return
	}

	httputil.WriteError(w, http.StatusNotFound, "Not Found", "file not available", r.URL.Path)
}
