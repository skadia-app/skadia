package handler

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

func (h *Handler) ListCustomMaps(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	maps, err := h.DB.ListCustomMaps(r.Context(), userID)
	if err != nil {
		slog.Error("list custom maps failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to list custom maps", r.URL.Path)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, maps)
}

func (h *Handler) CreateCustomMap(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	req, ok := httputil.DecodeJSON[model.CreateCustomMapRequest](w, r)
	if !ok {
		return
	}
	if req.Name == "" {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "name is required", r.URL.Path)
		return
	}
	if req.Color, ok = requestColor(w, r, "color", req.Color, model.DefaultCustomMapColor); !ok {
		return
	}
	m, err := h.DB.CreateCustomMap(r.Context(), userID, req.Name, req.Color, req.Description)
	if err != nil {
		slog.Error("create custom map failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to create custom map", r.URL.Path)
		return
	}
	httputil.WriteJSON(w, http.StatusCreated, m)
}

func (h *Handler) UpdateCustomMap(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	mapID := chi.URLParam(r, "mapID")
	req, ok := httputil.DecodeJSON[model.UpdateCustomMapRequest](w, r)
	if !ok {
		return
	}
	if req.Color, ok = requestColorPtr(w, r, "color", req.Color); !ok {
		return
	}
	m, err := h.DB.UpdateCustomMap(r.Context(), mapID, userID, req)
	if err != nil {
		slog.Error("update custom map failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to update custom map", r.URL.Path)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, m)
}

func (h *Handler) DeleteCustomMap(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	mapID := chi.URLParam(r, "mapID")

	imageFileIDs, err := h.DB.DeleteCustomMap(r.Context(), mapID, userID)
	if httputil.HandleDBErr(w, r, err, "custom map not found") {
		return
	}
	h.cleanupMarkerImageFiles(r.Context(), userID, imageFileIDs)
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) ListCustomMapMarkers(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	mapID := chi.URLParam(r, "mapID")
	markers, err := h.DB.ListCustomMapMarkers(r.Context(), mapID, userID)
	if err != nil {
		slog.Error("list custom map markers failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to list markers", r.URL.Path)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, markers)
}

func (h *Handler) CreateCustomMapMarker(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	mapID := chi.URLParam(r, "mapID")
	req, ok := httputil.DecodeJSON[model.CreateMarkerRequest](w, r)
	if !ok {
		return
	}
	// A marker without a color shows the color of its map.
	if req.Color, ok = requestColorPtr(w, r, "color", req.Color); !ok {
		return
	}
	if req.Name == "" {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "name is required", r.URL.Path)
		return
	}
	mk, err := h.DB.CreateCustomMapMarker(r.Context(), mapID, userID, req)
	if err != nil {
		slog.Error("create custom map marker failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to create marker", r.URL.Path)
		return
	}
	httputil.WriteJSON(w, http.StatusCreated, mk)
}

// UpdateCustomMapMarker changes the fields present in the body. "color": null
// removes the marker's own color; a missing, empty or blank color leaves it
// unchanged, as for every other color field.
func (h *Handler) UpdateCustomMapMarker(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	mapID := chi.URLParam(r, "mapID")
	markerID := chi.URLParam(r, "markerID")
	req, ok := httputil.DecodeJSON[model.UpdateMarkerRequest](w, r)
	if !ok {
		return
	}
	if req.Color.Value != nil {
		color, ok := requestColorPtr(w, r, "color", req.Color.Value)
		if !ok {
			return
		}
		req.Color = model.Optional[string]{Set: color != nil, Value: color}
	}
	mk, err := h.DB.UpdateCustomMapMarker(r.Context(), markerID, mapID, userID, req)
	if err != nil {
		slog.Error("update custom map marker failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to update marker", r.URL.Path)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, mk)
}

func (h *Handler) DeleteCustomMapMarker(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	mapID := chi.URLParam(r, "mapID")
	markerID := chi.URLParam(r, "markerID")

	imageFileID, err := h.DB.DeleteCustomMapMarker(r.Context(), markerID, mapID, userID)
	if httputil.HandleDBErr(w, r, err, "marker not found") {
		return
	}
	if imageFileID != nil {
		h.cleanupMarkerImageFiles(r.Context(), userID, []string{*imageFileID})
	}

	w.WriteHeader(http.StatusNoContent)
}

// UploadCustomMapMarkerImage uploads an image for a custom map marker and
// replaces a previous one.
// Supports multipart file upload (field "file"); a JSON body only returns the
// current marker.
// POST /api/v1/custom-maps/{mapID}/markers/{markerID}/image
func (h *Handler) UploadCustomMapMarkerImage(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	mapID := chi.URLParam(r, "mapID")
	markerID := chi.URLParam(r, "markerID")

	// Check ownership before reading the body.
	mk, err := h.DB.GetCustomMapMarker(r.Context(), markerID, mapID, userID)
	if httputil.HandleDBErr(w, r, err, "marker not found") {
		return
	}

	// JSON body path: legacy image_url assignment is no longer supported (column dropped).
	// Return current marker state for backward compatibility.
	if strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		httputil.WriteJSON(w, http.StatusOK, mk)
		return
	}

	if h.ShadowFS == nil {
		httputil.WriteError(w, http.StatusServiceUnavailable, "Service Unavailable", "no storage configured", r.URL.Path)
		return
	}

	// Multipart file upload path
	const maxImageSize = 10 << 20 // 10 MB
	r.Body = http.MaxBytesReader(w, r.Body, maxImageSize)
	if err := r.ParseMultipartForm(maxImageSize); err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "file too large (max 10 MB)", r.URL.Path)
		return
	}

	file, header, err := r.FormFile("file")
	if err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "no file in request", r.URL.Path)
		return
	}
	defer file.Close()

	data, err := io.ReadAll(file)
	if err != nil {
		slog.Error("read marker image data failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to read file", r.URL.Path)
		return
	}

	// Validate image type by inspecting the actual file bytes (magic bytes),
	// not the client-supplied Content-Type header which can be spoofed.
	detectedCT, errMsg := validateImageBytes(data)
	if errMsg != "" {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", errMsg, r.URL.Path)
		return
	}

	parentType := "marker"
	rec, putErr := h.ShadowFS.Put(r.Context(), shadowfs.FileEntry{
		UserID:         userID,
		FileType:       "media",
		ContentType:    detectedCT,
		FileName:       header.Filename,
		SizeBytes:      int64(len(data)),
		ParentType:     &parentType,
		ParentID:       &markerID,
		Tags:           map[string]string{"role": "marker_image"},
		DistinctUpload: true,
	}, bytes.NewReader(data))
	if putErr != nil {
		slog.Error("shadowfs upload marker image failed", "error", putErr)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to store marker image", r.URL.Path)
		return
	}

	updated, previousFileID, err := h.DB.SetCustomMapMarkerImage(r.Context(), markerID, mapID, userID, &rec.ID)
	if err != nil {
		// Remove an unlinked upload even if the request context was canceled.
		h.cleanupMarkerImageFiles(r.Context(), userID, []string{rec.ID})
		httputil.HandleDBErr(w, r, err, "marker not found")
		return
	}

	h.writeMarkerImageResult(w, r, updated, previousFileID)
}

// ServeCustomMapMarkerImage serves the image of a custom map marker.
// GET /api/v1/custom-maps/{mapID}/markers/{markerID}/image
func (h *Handler) ServeCustomMapMarkerImage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	mapID := chi.URLParam(r, "mapID")
	markerID := chi.URLParam(r, "markerID")

	mk, err := h.DB.GetCustomMapMarker(r.Context(), markerID, mapID, userID)
	if httputil.HandleDBErr(w, r, err, "marker not found") {
		return
	}
	version := r.URL.Query().Get("v")
	if mk.ImageFileID == nil || (version != "" && version != *mk.ImageFileID) {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "marker has no image", r.URL.Path)
		return
	}
	if h.ShadowFS == nil {
		httputil.WriteError(w, http.StatusServiceUnavailable, "Service Unavailable", "storage not configured", r.URL.Path)
		return
	}

	resolved, err := h.ShadowFS.Resolve(r.Context(), userID, *mk.ImageFileID)
	if err != nil {
		slog.Error("serve marker image: resolve failed", "marker_id", markerID, "file_id", *mk.ImageFileID, "error", err)
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "marker image not found", r.URL.Path)
		return
	}
	serveResolvedFile(w, r, resolved)
}

// ClearCustomMapMarkerImage removes the image of a custom map marker and
// deletes the stored file. Removing a missing image is not an error.
// DELETE /api/v1/custom-maps/{mapID}/markers/{markerID}/image
func (h *Handler) ClearCustomMapMarkerImage(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	mapID := chi.URLParam(r, "mapID")
	markerID := chi.URLParam(r, "markerID")

	updated, previousFileID, err := h.DB.SetCustomMapMarkerImage(r.Context(), markerID, mapID, userID, nil)
	if httputil.HandleDBErr(w, r, err, "marker not found") {
		return
	}
	h.writeMarkerImageResult(w, r, updated, previousFileID)
}

func (h *Handler) writeMarkerImageResult(w http.ResponseWriter, r *http.Request, marker model.CustomMapMarker, previousFileID *string) {
	result := struct {
		model.CustomMapMarker
		CleanupPending bool `json:"cleanup_pending,omitempty"`
	}{CustomMapMarker: marker}
	if previousFileID != nil {
		result.CleanupPending = h.cleanupMarkerImageFiles(r.Context(), marker.UserID, []string{*previousFileID})
	}
	httputil.WriteJSON(w, http.StatusOK, result)
}

func (h *Handler) cleanupMarkerImageFiles(ctx context.Context, userID string, fileIDs []string) bool {
	if len(fileIDs) == 0 {
		return false
	}
	storage, ok := h.ShadowFS.(interface {
		DeleteUnreferencedWithCleanup(context.Context, string, string) (bool, error)
	})
	if !ok {
		slog.Warn("reference-aware marker image cleanup requires unified storage", "file_ids", fileIDs)
		return true
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	pending := false
	for _, fileID := range fileIDs {
		incomplete, err := storage.DeleteUnreferencedWithCleanup(ctx, userID, fileID)
		if err != nil {
			slog.Warn("marker image cleanup failed", "file_id", fileID, "error", err)
		}
		pending = pending || incomplete || err != nil
	}
	return pending
}
