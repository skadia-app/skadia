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
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/skadia-app/skadia/services/api/internal/httpcache"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/imageutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
	"github.com/skadia-app/skadia/services/api/internal/storedfile"
)

// routePhotoParent is the ParentType for route photo files.
var routePhotoParent = "route_photo"

// UploadRoutePhoto handles POST /api/v1/routes/{id}/photos
// Accepts a multipart form with a "photo" field and stores the photo. Its smaller
// copies are made when they are first asked for.
func (h *Handler) UploadRoutePhoto(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	routeID := chi.URLParam(r, "id")

	if h.ShadowFS == nil {
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "storage not configured", r.URL.Path)
		return
	}

	// Verify ownership.
	_, err := h.DB.GetRoute(r.Context(), routeID, userID)
	if httputil.HandleDBErr(w, r, err, "route not found", "id", routeID) {
		return
	}

	maxUploadBytes := h.effectiveMaxUploadBytes(maxPhotoSize)
	httputil.AcceptUpload(w, r)
	r.Body = http.MaxBytesReader(w, r.Body, maxUploadBytes)
	defer removeFormFiles(r)
	if err := r.ParseMultipartForm(min(maxUploadBytes, maxFormMemory)); err != nil {
		if httputil.WriteUploadStalled(w, r, err) {
			return
		}
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "file too large", r.URL.Path)
		return
	}

	file, header, err := r.FormFile("photo")
	if err != nil {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "no photo in request", r.URL.Path)
		return
	}
	defer file.Close()

	// Quick pre-check on client-supplied Content-Type.
	ctFromHeader := header.Header.Get("Content-Type")
	if ctFromHeader != "" && !strings.HasPrefix(ctFromHeader, "image/") {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "only images allowed", r.URL.Path)
		return
	}

	data, err := io.ReadAll(file)
	if err != nil {
		slog.Error("read route photo data failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to read file", r.URL.Path)
		return
	}

	ct := uploadedMediaType(data, header.Filename)
	if !strings.HasPrefix(ct, "image/") {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "only images allowed", r.URL.Path)
		return
	}

	hash := fmt.Sprintf("%x", sha256.Sum256(data))
	tracker := directUploadTracker(r.Context(), h.DB, userID, header.Filename, int64(len(data)), model.ImportTypePhoto, hash, map[string]any{
		"target_type":  "route_photo",
		"route_id":     routeID,
		"content_type": ct,
		"steps":        []directImportStep{{Key: "upload", Label: "Upload", Status: "pending"}},
	})

	releaseLimit, limitErr := h.enforceRoutePhotoLimit(r.Context(), userID, routeID)
	if limitErr != nil {
		if _, ok := errors.AsType[*routePhotoLimitError](limitErr); ok {
			tracker.Skipped(r.Context(), "limit_reached", nil)
		} else {
			tracker.Error(r.Context(), limitErr)
		}
		if writeMediaUploadProblem(w, r, limitErr) {
			return
		}
		slog.Error("route photo limit check failed", "error", limitErr)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to check photo limit", r.URL.Path)
		return
	}
	if releaseLimit != nil {
		defer releaseLimit()
	}

	// Capture context for cleanup closures — request context may be cancelled after response.
	cleanupCtx := context.WithoutCancel(r.Context())

	// Upload original photo to ShadowFS.
	rec, putErr := h.ShadowFS.Put(r.Context(), shadowfs.FileEntry{
		UserID:      userID,
		FileType:    "media",
		ContentType: ct,
		FileName:    header.Filename,
		SizeBytes:   int64(len(data)),
		FileHash:    hash,
		ParentType:  &routePhotoParent,
		ParentID:    &routeID,
		Tags:        map[string]string{"role": "photo"},
	}, bytes.NewReader(data))
	if putErr != nil {
		tracker.Error(r.Context(), putErr)
		if writeMediaUploadProblem(w, r, putErr) {
			return
		}
		slog.Error("shadowfs upload route photo failed", "error", putErr)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to store photo", r.URL.Path)
		return
	}
	photoFileID := rec.ID

	cleanup := func() {
		if delErr := h.ShadowFS.Delete(cleanupCtx, userID, photoFileID); delErr != nil {
			slog.Warn("shadowfs orphan cleanup failed", "file_id", photoFileID, "error", delErr)
		}
	}

	photo := model.RoutePhoto{
		RouteID:      routeID,
		UserID:       userID,
		FileHash:     hash,
		OriginalName: &header.Filename,
	}

	saved, err := h.DB.InsertRoutePhoto(r.Context(), photo)
	if err != nil {
		tracker.Error(r.Context(), err)
		slog.Error("insert route photo failed", "error", err)
		cleanup()
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to save photo", r.URL.Path)
		return
	}

	// Link ShadowFS record to domain row.
	if _, dbErr := h.DB.Pool.Exec(r.Context(),
		`UPDATE route_photos SET file_id = $1 WHERE id = $2`,
		photoFileID, saved.ID,
	); dbErr != nil {
		tracker.Error(r.Context(), dbErr)
		slog.Error("route_photos: set file_id failed", "photo_id", saved.ID, "error", dbErr)
		if _, delErr := h.DB.Pool.Exec(cleanupCtx,
			`DELETE FROM route_photos WHERE id = $1 AND user_id = $2`,
			saved.ID, userID,
		); delErr != nil {
			slog.Warn("route_photos: cleanup row after file link failure failed", "photo_id", saved.ID, "error", delErr)
		}
		cleanup()
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to save photo", r.URL.Path)
		return
	}

	setDirectImportMetadata(r.Context(), tracker, map[string]any{
		"target_type":  "route_photo",
		"target_id":    saved.ID,
		"route_id":     routeID,
		"file_id":      photoFileID,
		"content_type": ct,
		"steps":        []directImportStep{{Key: "upload", Label: "Upload", Status: "completed"}},
	})
	tracker.Completed(r.Context(), "")

	saved.FileID = photoFileID
	setRoutePhotoURLs(routeID, &saved)
	httputil.WriteJSON(w, http.StatusCreated, saved)
}

func setRoutePhotoURLs(routeID string, p *model.RoutePhoto) {
	base := "/routes/" + routeID + "/photos/" + p.ID
	p.ThumbURL = base + "/thumb"
	p.PreviewURL = base + "/preview"
	p.FullURL = base + "/full"
}

func setRoutePhotoListURLs(routeID string, photos []model.RoutePhoto) {
	for i := range photos {
		setRoutePhotoURLs(routeID, &photos[i])
	}
}

// StreamRoutePhotoFull handles GET /api/v1/routes/{id}/photos/{photoId}/full.
func (h *Handler) StreamRoutePhotoFull(w http.ResponseWriter, r *http.Request) {
	userID, photo, ok := h.requestedRoutePhoto(w, r)
	if !ok {
		return
	}
	rc, getErr := h.ShadowFS.Get(r.Context(), userID, photo.fileID)
	if getErr != nil {
		slog.Warn("stream route photo: ShadowFS.Get failed", "file_id", photo.fileID, "error", getErr)
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "photo not available", r.URL.Path)
		return
	}
	defer rc.Close()

	fileName := photo.fileName
	if fileName == "" {
		fileName = "route-photo"
	}
	storedfile.SetServeHeaders(w.Header(), photo.contentType, fileName)
	httpcache.Set(w.Header(), httpcache.NoStore)
	if photo.sizeBytes > 0 {
		w.Header().Set("Content-Length", strconv.FormatInt(photo.sizeBytes, 10))
	}
	io.Copy(w, rc) //nolint:errcheck
}

// StreamRoutePhotoThumb handles GET /api/v1/routes/{id}/photos/{photoId}/thumb.
func (h *Handler) StreamRoutePhotoThumb(w http.ResponseWriter, r *http.Request) {
	if userID, photo, ok := h.requestedRoutePhoto(w, r); ok {
		h.serveImageCopy(w, r, userID, photo.storedImage, imageutil.Thumbnail)
	}
}

// StreamRoutePhotoPreview handles GET /api/v1/routes/{id}/photos/{photoId}/preview.
// The copy has the preview size the user has set.
func (h *Handler) StreamRoutePhotoPreview(w http.ResponseWriter, r *http.Request) {
	userID, photo, ok := h.requestedRoutePhoto(w, r)
	if !ok {
		return
	}
	size := ""
	if settings, err := h.DB.GetEnrichmentSettings(r.Context(), userID); err != nil {
		slog.Warn("route photo preview: load settings failed", "error", err)
	} else {
		size = settings.PhotoPreviewSize
	}
	h.serveImageCopy(w, r, userID, photo.storedImage, imageutil.Preview(size, photo.contentType))
}

type routePhotoFile struct {
	storedImage
	sizeBytes int64
}

// requestedRoutePhoto loads the file of the route photo named in the address if
// route and photo belong to the user, and answers the request otherwise.
func (h *Handler) requestedRoutePhoto(w http.ResponseWriter, r *http.Request) (userID string, file routePhotoFile, ok bool) {
	userID, ok = httputil.RequireUserID(w, r)
	if !ok {
		return "", file, false
	}
	notFound := func(detail string) (string, routePhotoFile, bool) {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", detail, r.URL.Path)
		return "", routePhotoFile{}, false
	}
	routeID := chi.URLParam(r, "id")
	if _, err := h.DB.GetRoute(r.Context(), routeID, userID); err != nil {
		return notFound("photo not found")
	}
	photo, err := h.DB.GetRoutePhoto(r.Context(), routeID, chi.URLParam(r, "photoId"), userID)
	if err != nil {
		return notFound("photo not found")
	}
	if h.ShadowFS == nil || photo.FileID == "" {
		return notFound("photo not available")
	}
	file.fileID = photo.FileID
	file.contentType, file.fileName, file.sizeBytes = h.routePhotoFileMetadata(r.Context(), userID, photo.FileID)
	return userID, file, true
}

func (h *Handler) routePhotoFileMetadata(ctx context.Context, userID, fileID string) (contentType, fileName string, sizeBytes int64) {
	_ = h.DB.Pool.QueryRow(ctx,
		`SELECT content_type, file_name, size_bytes
		 FROM user_files
		 WHERE id = $1 AND user_id = $2 AND status = 'active'`,
		fileID, userID,
	).Scan(&contentType, &fileName, &sizeBytes)
	return contentType, fileName, sizeBytes
}

// DeleteRoutePhoto handles DELETE /api/v1/routes/{id}/photos/{photoId}
func (h *Handler) DeleteRoutePhoto(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	routeID := chi.URLParam(r, "id")
	photoID := chi.URLParam(r, "photoId")

	// Verify route ownership.
	_, err := h.DB.GetRoute(r.Context(), routeID, userID)
	if httputil.HandleDBErr(w, r, err, "route not found", "id", routeID) {
		return
	}

	fileID, err := h.DB.DeleteRoutePhoto(r.Context(), photoID, userID, routeID)
	if err != nil {
		slog.Error("delete route photo failed", "error", err)
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "photo not found", r.URL.Path)
		return
	}

	if h.ShadowFS != nil && fileID != "" {
		// Delete the main photo file.
		if delErr := h.ShadowFS.Delete(r.Context(), userID, fileID); delErr != nil {
			slog.Warn("delete route photo: ShadowFS.Delete failed", "file_id", fileID, "error", delErr)
		}
		// Uploads used to store thumbnails and previews for the photo ID.
		derivRows, derivErr := h.DB.Pool.Query(r.Context(),
			`SELECT id::text FROM user_files
			 WHERE user_id = $1 AND parent_type = 'route_photo' AND parent_id = $2`,
			userID, photoID,
		)
		if derivErr == nil {
			defer derivRows.Close()
			for derivRows.Next() {
				var derivID string
				if scanErr := derivRows.Scan(&derivID); scanErr == nil && derivID != "" {
					if delErr := h.ShadowFS.Delete(r.Context(), userID, derivID); delErr != nil {
						slog.Warn("delete route photo: ShadowFS.Delete derivative failed", "deriv_id", derivID, "error", delErr)
					}
				}
			}
		}
	}

	w.WriteHeader(http.StatusNoContent)
}

// reorderRoutePhotosRequest is the JSON body for PUT /routes/{id}/photos/reorder.
type reorderRoutePhotosRequest struct {
	PhotoIDs []string `json:"photo_ids"`
}

// ReorderRoutePhotos handles PUT /api/v1/routes/{id}/photos/reorder
func (h *Handler) ReorderRoutePhotos(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	routeID := chi.URLParam(r, "id")

	// Verify route ownership.
	_, err := h.DB.GetRoute(r.Context(), routeID, userID)
	if httputil.HandleDBErr(w, r, err, "route not found", "id", routeID) {
		return
	}

	req, ok := httputil.DecodeJSON[reorderRoutePhotosRequest](w, r)
	if !ok {
		return
	}
	if len(req.PhotoIDs) == 0 {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "photo_ids required", r.URL.Path)
		return
	}

	if err := h.DB.ReorderRoutePhotos(r.Context(), routeID, req.PhotoIDs); err != nil {
		slog.Error("reorder route photos failed", "error", err, "route_id", routeID)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to reorder photos", r.URL.Path)
		return
	}

	httputil.WriteJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}
