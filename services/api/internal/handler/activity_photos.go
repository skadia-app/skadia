package handler

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/capabilities"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/event"
	"github.com/skadia-app/skadia/services/api/internal/httpcache"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/imageutil"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/outbound"
	"github.com/skadia-app/skadia/services/api/internal/photofile"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
	"github.com/skadia-app/skadia/services/api/internal/storedfile"
)

const maxPhotoSize = 200 << 20 // 200 MB (Videos können größer sein)

func (h *Handler) UploadActivityPhoto(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	activityID := chi.URLParam(r, "id")

	// Verify ownership before accepting upload.
	activity, err := h.DB.GetActivity(r.Context(), activityID)
	if err != nil {
		slog.Error("upload photo: get activity failed", "id", activityID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load activity", r.URL.Path)
		return
	}
	if activity == nil || activity.UserID != userID {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "activity not found", r.URL.Path)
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

	// Datei vollstaendig lesen
	data, err := io.ReadAll(file)
	if err != nil {
		slog.Error("read photo data failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to read file", r.URL.Path)
		return
	}

	ct := uploadedMediaType(data, header.Filename)
	if !strings.HasPrefix(ct, "image/") && !strings.HasPrefix(ct, "video/") {
		httputil.WriteError(w, http.StatusBadRequest, "Bad Request", "only images and videos are allowed", r.URL.Path)
		return
	}

	hashStr := fmt.Sprintf("%x", sha256.Sum256(data))
	tracker := directUploadTracker(r.Context(), h.DB, userID, header.Filename, int64(len(data)), directMediaImportType(ct), hashStr, map[string]any{
		"target_type":  "activity_photo",
		"activity_id":  activityID,
		"content_type": ct,
		"steps":        []directImportStep{{Key: "upload", Label: "Upload", Status: "pending"}},
	})

	// Delegate all remaining processing (dedup, pHash, thumbnails, S3 upload, DB insert,
	// CLIP embed event) to the shared ImportService.ProcessPhoto pipeline.
	photoMeta := importer.PhotoMetadata{
		OriginalFilename: header.Filename,
		ContentType:      ct,
	}

	result, err := h.ImportService.ProcessPhotoWithOptions(r.Context(), userID, activityID, data, photoMeta, importer.PhotoProcessOptions{
		EnforceActivityPhotoLimit: true,
	})
	if err != nil {
		if errors.Is(err, importer.ErrActivityPhotoLimitExceeded) {
			tracker.Skipped(r.Context(), "limit_reached", &activityID)
		} else {
			tracker.Error(r.Context(), err)
		}
		if writeMediaUploadProblem(w, r, err) {
			return
		}
		slog.Error("upload photo: ProcessPhoto failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to process photo", r.URL.Path)
		return
	}

	metadata := map[string]any{
		"target_type":  "activity_photo",
		"target_id":    result.PhotoID,
		"activity_id":  activityID,
		"content_type": ct,
		"steps":        []directImportStep{{Key: "upload", Label: "Upload", Status: "completed"}},
	}
	setDirectImportMetadata(r.Context(), tracker, metadata)
	switch result.Status {
	case "duplicate_exact", "duplicate_phash":
		tracker.Skipped(r.Context(), "duplicate", &activityID)
		httputil.WriteJSON(w, http.StatusOK, map[string]string{"status": "duplicate"})
	case "replaced":
		tracker.Completed(r.Context(), activityID)
		httputil.WriteJSON(w, http.StatusOK, map[string]string{"status": "replaced", "photo_id": result.PhotoID})
	default:
		tracker.Completed(r.Context(), activityID)
		// "created" — ProcessPhoto already stored the original and linked file_id.
		saved, err := h.DB.GetActivityPhoto(r.Context(), result.PhotoID, userID)
		if err != nil {
			slog.Error("upload photo: fetch saved photo failed", "photo_id", result.PhotoID, "error", err)
			httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load saved photo", r.URL.Path)
			return
		}
		setPhotoURLs(&saved)
		httputil.WriteJSON(w, http.StatusCreated, saved)
	}
}

func (h *Handler) ListActivityPhotos(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	activityID := chi.URLParam(r, "id")

	// Verify ownership before listing photos.
	activity, err := h.DB.GetActivity(r.Context(), activityID)
	if err != nil {
		slog.Error("list activity photos: get activity failed", "id", activityID, "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to load activity", r.URL.Path)
		return
	}
	if activity == nil || activity.UserID != userID {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "activity not found", r.URL.Path)
		return
	}

	photos, err := h.DB.ListActivityPhotos(r.Context(), activityID, userID)
	if err != nil {
		slog.Error("list activity photos failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to list photos", r.URL.Path)
		return
	}

	// Batch-fetch thumbnail file_ids from user_files in a single query.
	// photoIDs come from a user_id-scoped DB query above — safe to use as batch parameter.
	photoIDs := make([]string, len(photos))
	for i, p := range photos {
		photoIDs[i] = p.ID
	}
	thumbs := h.batchFetchThumbs(r.Context(), photoIDs, userID)

	for i := range photos {
		setPhotoURLs(&photos[i])
		if thumbs != nil {
			photos[i].ThumbFileID = thumbs[photos[i].ID]
		}
	}
	httputil.WriteJSON(w, http.StatusOK, photos)
}

func (h *Handler) DeleteActivityPhoto(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	photoID := chi.URLParam(r, "photoID")
	fileID, err := h.DB.DeleteActivityPhoto(r.Context(), photoID, userID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			httputil.WriteError(w, http.StatusNotFound, "Not Found", "photo not found", r.URL.Path)
			return
		}
		slog.Error("delete activity photo failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to delete photo", r.URL.Path)
		return
	}

	// ShadowFS: delete original + any registered sidecar for this photo.
	if h.ShadowFS != nil && fileID != "" {
		if delErr := h.ShadowFS.Delete(r.Context(), userID, fileID); delErr != nil {
			slog.Warn("delete activity photo: ShadowFS.Delete failed", "file_id", fileID, "error", delErr)
		}
		// Delete any sidecar registered with parent_type='photo', parent_id=photoID.
		if sidecarRows, listErr := h.DB.Pool.Query(r.Context(),
			`SELECT id::text FROM user_files WHERE user_id = $1 AND parent_type = 'photo' AND parent_id = $2`,
			userID, photoID,
		); listErr == nil {
			defer sidecarRows.Close()
			for sidecarRows.Next() {
				var sidecarID string
				if scanErr := sidecarRows.Scan(&sidecarID); scanErr == nil && sidecarID != "" {
					if delErr := h.ShadowFS.Delete(r.Context(), userID, sidecarID); delErr != nil {
						slog.Warn("delete activity photo: ShadowFS.Delete sidecar failed", "sidecar_id", sidecarID, "error", delErr)
					}
				}
			}
		}
	}

	w.WriteHeader(http.StatusNoContent)
}

// StreamActivityPhotoThumb handles GET /api/v1/photos/{photoID}/thumb.
func (h *Handler) StreamActivityPhotoThumb(w http.ResponseWriter, r *http.Request) {
	h.streamPhotoRendition(w, r, importer.PhotoThumb)
}

// StreamActivityPhotoPreview handles GET /api/v1/photos/{photoID}/preview.
func (h *Handler) StreamActivityPhotoPreview(w http.ResponseWriter, r *http.Request) {
	h.streamPhotoRendition(w, r, importer.PhotoPreview)
}

// StreamActivityPhotoCard handles GET /api/v1/photos/{photoID}/card, the size
// for photo tiles. It is made from the preview, which is upright, readable and
// quick to load whatever the original is, or else from the original.
func (h *Handler) StreamActivityPhotoCard(w http.ResponseWriter, r *http.Request) {
	userID, photo, ok := h.requestedPhoto(w, r)
	if !ok {
		return
	}
	img := storedImage{fileID: h.photoRenditionFileID(r.Context(), userID, photo.ID, importer.PhotoPreview), contentType: "image/jpeg"}
	if img.fileID == "" && photo.FileID != nil && strings.HasPrefix(photo.ContentType, "image/") {
		img = storedImage{fileID: *photo.FileID, contentType: photo.ContentType, fileName: photo.OriginalFilename}
	}
	if img.fileID == "" {
		// A video without a preview still has a thumbnail.
		h.streamPhotoRendition(w, r, importer.PhotoThumb)
		return
	}
	resolved, err := h.resolveImageCopy(r.Context(), userID, img, imageutil.Card)
	if err != nil {
		// The preview was deleted or replaced in the meantime.
		h.streamPhotoRendition(w, r, importer.PhotoPreview)
		return
	}
	serveResolvedFile(w, r, resolved)
}

// requestedPhoto loads the photo named in the address if it belongs to the
// user, and answers the request otherwise.
func (h *Handler) requestedPhoto(w http.ResponseWriter, r *http.Request) (userID string, photo model.ActivityPhoto, ok bool) {
	userID, ok = httputil.RequireUserID(w, r)
	if !ok {
		return "", photo, false
	}
	photo, err := h.DB.GetActivityPhoto(r.Context(), chi.URLParam(r, "photoID"), userID)
	if err != nil || h.ShadowFS == nil {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "photo not found", r.URL.Path)
		return "", photo, false
	}
	return userID, photo, true
}

// photoRenditionFileID returns the file of the newest thumbnail or preview of a
// photo, or "" if it has none.
func (h *Handler) photoRenditionFileID(ctx context.Context, userID, photoID string, kind importer.PhotoRendition) string {
	var id string
	err := h.DB.Pool.QueryRow(ctx,
		`SELECT id::text FROM user_files
		 WHERE user_id = $1 AND file_type = $3
		   AND parent_type = 'photo' AND parent_id = $2
		   AND status = 'active'
		 ORDER BY created_at DESC LIMIT 1`,
		userID, photoID, string(kind),
	).Scan(&id)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		slog.Warn("look up photo rendition failed", "photo_id", photoID, "kind", kind, "error", err)
	}
	return id
}

// streamPhotoRendition sends the thumbnail or preview of a photo, or the photo
// itself if it has none.
func (h *Handler) streamPhotoRendition(w http.ResponseWriter, r *http.Request, kind importer.PhotoRendition) {
	userID, photo, ok := h.requestedPhoto(w, r)
	if !ok {
		return
	}
	fileIDs := []string{h.photoRenditionFileID(r.Context(), userID, photo.ID, kind)}
	if photo.FileID != nil {
		fileIDs = append(fileIDs, *photo.FileID)
	}
	for _, fileID := range fileIDs {
		if fileID == "" {
			continue
		}
		resolved, err := h.ShadowFS.Resolve(r.Context(), userID, fileID)
		if err == nil {
			serveResolvedFile(w, r, resolved)
			return
		}
		slog.Warn("stream photo: ShadowFS.Resolve failed", "photo_id", photo.ID, "kind", kind, "file_id", fileID, "error", err)
	}
	httputil.WriteError(w, http.StatusNotFound, "Not Found", string(kind)+" not available", r.URL.Path)
}

func (h *Handler) StreamActivityPhotoFull(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	photoID := chi.URLParam(r, "photoID")
	photo, err := h.DB.GetActivityPhoto(r.Context(), photoID, userID)
	if err != nil {
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "photo not found", r.URL.Path)
		return
	}

	// ShadowFS path (preferred): resolve via file_id when available.
	if h.ShadowFS != nil && photo.FileID != nil && *photo.FileID != "" {
		resolved, resolveErr := h.ShadowFS.Resolve(r.Context(), userID, *photo.FileID)
		if resolveErr == nil {
			serveResolvedFile(w, r, resolved)
			return
		}
		slog.Warn("stream photo full: ShadowFS.Resolve failed, falling back to S3", "file_id", *photo.FileID, "error", resolveErr)
	}

	httputil.WriteError(w, http.StatusNotFound, "Not Found", "photo not available", r.URL.Path)
}

// patchPhotoLocationRequest is the body for PATCH /activities/{id}/photos/{photoID}.
type patchPhotoLocationRequest struct {
	Lat            *float64   `json:"lat"`
	Lng            *float64   `json:"lng"`
	TakenAt        *time.Time `json:"taken_at"`
	LocationSource string     `json:"location_source"`
}

// PatchActivityPhotoLocation handles PATCH /api/v1/activities/{id}/photos/{photoID}.
// Updates the GPS position and/or timestamp of a photo. When location_source is
// 'manual' a meta-sidecar JSON is written to S3 so the original file remains untouched.
func (h *Handler) PatchActivityPhotoLocation(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	photoID := chi.URLParam(r, "photoID")

	req, ok := httputil.DecodeJSON[patchPhotoLocationRequest](w, r)
	if !ok {
		return
	}

	// Default location_source to 'manual' when not provided.
	if req.LocationSource == "" {
		req.LocationSource = "manual"
	}

	photo, err := h.DB.UpdateActivityPhotoLocation(
		r.Context(), photoID, userID,
		req.Lat, req.Lng, req.TakenAt, req.LocationSource,
	)
	if err != nil {
		slog.Error("patch photo location: update failed", "photo_id", photoID, "error", err)
		httputil.WriteError(w, http.StatusNotFound, "Not Found", "photo not found or not owned by user", r.URL.Path)
		return
	}

	// ShadowFS: write .meta companion when position was manually set.
	if req.LocationSource == "manual" && photo.FileID != nil && *photo.FileID != "" {
		if err := h.writePhotoMetaSidecar(r.Context(), userID, *photo.FileID, req); err != nil {
			slog.Warn("photo meta sidecar: write failed", "file_id", *photo.FileID, "error", err)
		}
	}

	setPhotoURLs(&photo)
	httputil.WriteJSON(w, http.StatusOK, photo)
}

// writePhotoMetaSidecar writes a .meta companion alongside the photo file.
// Uses PutCompanion (no own user_files entry — tracked via has_sidecar on the photo's
// user_files row). The original photo file remains untouched.
func (h *Handler) writePhotoMetaSidecar(ctx context.Context, userID, fileID string, req patchPhotoLocationRequest) error {
	type metaSidecar struct {
		Lat            *float64   `json:"lat"`
		Lng            *float64   `json:"lng"`
		TakenAt        *time.Time `json:"taken_at,omitempty"`
		LocationSource string     `json:"location_source"`
		UpdatedAt      time.Time  `json:"updated_at"`
	}

	meta := metaSidecar{
		Lat:            req.Lat,
		Lng:            req.Lng,
		TakenAt:        req.TakenAt,
		LocationSource: req.LocationSource,
		UpdatedAt:      time.Now().UTC(),
	}

	sidecarBytes, err := json.Marshal(meta)
	if err != nil || h.ShadowFS == nil {
		return err
	}
	return h.ShadowFS.PutCompanion(ctx, userID, fileID, ".meta", sidecarBytes)
}

// RecomputePhotoPreviews makes the previews of all photos of the user anew in
// the size of the current setting.
func (h *Handler) RecomputePhotoPreviews(w http.ResponseWriter, r *http.Request) {
	h.recomputePhotoRenditions(w, r, importer.PhotoPreview, "photo_preview_recompute")
}

// RecomputePhotoThumbnails makes the thumbnails of all photos of the user anew.
func (h *Handler) RecomputePhotoThumbnails(w http.ResponseWriter, r *http.Request) {
	h.recomputePhotoRenditions(w, r, importer.PhotoThumb, "photo_thumb_recompute")
}

func (h *Handler) recomputePhotoRenditions(w http.ResponseWriter, r *http.Request, kind importer.PhotoRendition, jobType string) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	if h.ShadowFS == nil {
		httputil.WriteJSON(w, http.StatusOK, map[string]any{"status": "ok", "fixed": 0, "message": "ShadowFS not configured"})
		return
	}

	photos, err := h.DB.ListAllUserPhotos(r.Context(), userID)
	if err != nil {
		slog.Error("recompute photo renditions: list photos failed", "kind", kind, "err", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to list photos", r.URL.Path)
		return
	}

	jobID, err := h.registerJob(r.Context(), userID, jobType, nil, nil, int64(len(photos)))
	if err != nil {
		slog.Error("recompute photo renditions: create job failed", "kind", kind, "err", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to create job", r.URL.Path)
		return
	}

	h.goLocalJob(r.Context(), jobType, jobID, jobType, userID, func(ctx context.Context) {
		failed := 0
		for i, photo := range photos {
			if ctx.Err() != nil {
				break
			}
			if err := h.ImportService.RefreshPhotoRendition(ctx, userID, photo.ID, kind); err != nil {
				failed++
				slog.Warn("recompute photo renditions: photo failed", "kind", kind, "photo_id", photo.ID, "err", err)
			}
			_ = h.DB.UpdateBackgroundJobProgress(dbaccount.System(ctx, dbaccount.Jobs), jobID, int64(i+1))
		}
		failure := ""
		if failed > 0 {
			failure = fmt.Sprintf("%d of %d photos failed", failed, len(photos))
		}
		_ = h.DB.CompleteBackgroundJob(dbaccount.System(ctx, dbaccount.Jobs), jobID, failed > 0, failure)
		slog.Info("recompute photo renditions done", "kind", kind, "failed", failed, "total", len(photos))
	})

	httputil.WriteJSON(w, http.StatusAccepted, map[string]any{"job_id": jobID, "total": len(photos)})
}

// RecomputePhotoEmbeddings re-queues CLIP embedding computation for all user
// active photos that have no embedding, explicitly retrying terminal failures.
// Runs as a background job; returns 202 Accepted immediately.
func (h *Handler) RecomputePhotoEmbeddings(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	if !h.requireFeatureAvailable(w, r, capabilities.KeyPhotoEmbeddings) {
		return
	}

	photos, err := h.DB.RetryPhotosWithoutEmbedding(r.Context(), userID)
	if err != nil {
		slog.Error("recompute embeddings: failed to query photos without embedding", "err", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to list photos", r.URL.Path)
		return
	}

	// Read before the job is registered: afterwards the request may be gone.
	clipFrames := 4
	if s, err := h.DB.GetEnrichmentSettings(r.Context(), userID); err == nil && s.VideoClipFrames > 0 {
		clipFrames = s.VideoClipFrames
	}

	jobID, err := h.registerJob(r.Context(), userID, "photo_embed_backfill", nil, nil, int64(len(photos)))
	if err != nil {
		slog.Error("recompute embeddings: failed to create background job", "err", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to create job", r.URL.Path)
		return
	}

	h.goLocalJob(r.Context(), "photo-embeddings-recompute", jobID, "photo_embed_backfill", userID, func(ctx context.Context) {
		published := int64(0)
		anyFailed := false

		for _, photo := range photos {
			if h.PhotoEmbedPublisher != nil {
				var embedFileID string
				if photo.FileID != nil {
					embedFileID = *photo.FileID
				}
				ev := event.PhotoEmbedEvent{
					PhotoID:         photo.ID,
					UserID:          userID,
					FileID:          embedFileID,
					VideoClipFrames: clipFrames,
				}
				if err := h.PhotoEmbedPublisher.PublishPhotoEmbed(ev); err != nil {
					slog.Warn("recompute embeddings: publish failed", "photo_id", photo.ID, "err", err)
					anyFailed = true
				}
			}
			published++
			_ = h.DB.UpdateBackgroundJobProgress(dbaccount.System(ctx, dbaccount.Jobs), jobID, published)
		}

		_ = h.DB.CompleteBackgroundJob(dbaccount.System(ctx, dbaccount.Jobs), jobID, anyFailed, "")
	})

	httputil.WriteJSON(w, http.StatusAccepted, map[string]any{
		"job_id": jobID,
		"queued": len(photos),
	})
}

func (h *Handler) ListMapPhotos(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}
	entries, err := h.DB.ListMapPhotos(r.Context(), userID)
	if err != nil {
		slog.Error("list map photos failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to list map photos", r.URL.Path)
		return
	}
	for i := range entries {
		entries[i].ThumbURL = "/photos/" + entries[i].ID + "/thumb"
	}
	httputil.WriteJSON(w, http.StatusOK, entries)
}

// batchFetchThumbs performs a single batch query to fetch thumbnail file_ids for a list
// of photo IDs. The photoIDs MUST originate from a prior user_id-scoped query — never
// pass user-supplied IDs directly. Returns a map of photoID → thumb user_files.id.
func (h *Handler) batchFetchThumbs(ctx context.Context, photoIDs []string, userID string) map[string]string {
	if h.ShadowFS == nil || len(photoIDs) == 0 {
		return nil
	}
	thumbs := make(map[string]string, len(photoIDs))
	rows, err := h.DB.Pool.Query(ctx,
		`SELECT DISTINCT ON (parent_id) parent_id::text, id::text
		 FROM user_files
		 WHERE parent_type = 'photo' AND parent_id = ANY($1::uuid[])
		   AND file_type = 'thumb' AND user_id = $2
		   AND status = 'active'
		 ORDER BY parent_id, created_at DESC`,
		photoIDs, userID)
	if err != nil {
		slog.Warn("batchFetchThumbs: query failed", "error", err)
		return thumbs
	}
	defer rows.Close()
	for rows.Next() {
		var parentID, thumbFileID string
		if scanErr := rows.Scan(&parentID, &thumbFileID); scanErr == nil {
			thumbs[parentID] = thumbFileID
		}
	}
	return thumbs
}

// setPhotoURLs sets the computed URL fields on an ActivityPhoto.
// NOTE: paths are relative to /api/v1 — the frontend's apiClient/apiDownload
// automatically prepends API_BASE (/api/v1), so we must NOT include it here.
func setPhotoURLs(p *model.ActivityPhoto) {
	base := "/photos/" + p.ID
	p.ThumbURL = base + "/thumb"
	p.CardURL = base + "/card"
	p.FullURL = base + "/full"
	p.PreviewURL = base + "/preview"
}

// uploadedMediaType is photofile.DetectMediaType for a file that the client
// sends; the Content-Type it claims does not count. Uploads accept a file by
// its type, so one that only its name calls a JPEG, PNG or WebP image stays
// unknown, as does an empty one: these formats always begin with a signature.
func uploadedMediaType(data []byte, filename string) string {
	ct, named := photofile.DetectMediaType(data, filename)
	if named && (len(data) == 0 || ct == "image/jpeg" || ct == "image/png" || ct == "image/webp") {
		return "application/octet-stream"
	}
	return ct
}

// fileExtForContentType gibt die passende Dateiendung (inkl. Punkt) für einen Content-Type zurück.
// Wenn der Original-Dateiname eine bekannte Endung hat, wird diese bevorzugt.
func fileExtForContentType(ct, originalFilename string) string {
	// Endung aus Originaldateinamen extrahieren wenn vorhanden
	if dot := strings.LastIndex(originalFilename, "."); dot >= 0 {
		origExt := strings.ToLower(originalFilename[dot:])
		switch origExt {
		case ".jpg", ".jpeg", ".png", ".gif", ".webp", ".tiff", ".tif",
			".heic", ".heif", ".avif", ".jxl",
			".mp4", ".m4v", ".mov", ".avi", ".mkv", ".webm":
			return origExt
		}
	}
	// Fallback: aus Content-Type ableiten
	switch {
	case strings.Contains(ct, "png"):
		return ".png"
	case strings.Contains(ct, "gif"):
		return ".gif"
	case strings.Contains(ct, "webp"):
		return ".webp"
	case strings.Contains(ct, "heic") || strings.Contains(ct, "heif"):
		return ".heic"
	case strings.Contains(ct, "avif"):
		return ".avif"
	case strings.Contains(ct, "jxl"):
		return ".jxl"
	case strings.Contains(ct, "video/mp4"):
		return ".mp4"
	case strings.Contains(ct, "quicktime"):
		return ".mov"
	case strings.Contains(ct, "x-msvideo"):
		return ".avi"
	case strings.Contains(ct, "x-matroska"):
		return ".mkv"
	case strings.Contains(ct, "webm"):
		return ".webm"
	default:
		return ".jpg"
	}
}

// serveResolvedFile writes a ResolvedFile to the HTTP response.
// For local backend: streams the file directly via http.ServeContent (Range/ETag).
// For S3 backend: proxies the pre-signed URL through the API server.
//
// The stored content type only decides the response type through
// storedfile.SetServeHeaders: allowlisted passive types are shown inline,
// everything else is sent as an application/octet-stream attachment. The
// file headers are set once the file is open or the upstream answered, so
// error responses do not carry them; http.ServeContent keeps the
// Content-Type set here.
//
// The file belongs to an account, so the browser never reuses it unasked.
// Where the answer carries a validator the browser may keep it and ask before
// each reuse; every caller has checked access by then. The validator is an
// ETag that names one version of the file (storedFileVersion); no
// Last-Modified is sent, because its comparison confirms a file with an
// equal or earlier time whatever its content. Without a validator the answer
// is not stored. A caller that set a policy keeps it.
func serveResolvedFile(w http.ResponseWriter, r *http.Request, resolved shadowfs.ResolvedFile) {
	// version is the ETag of the answer, empty where none can be formed.
	setFileHeaders := func(version string) {
		storedfile.SetServeHeaders(w.Header(), resolved.ContentType, resolved.FileName)
		policy := httpcache.NoStore
		if version != "" {
			w.Header().Set("ETag", version)
			policy = httpcache.PrivateRevalidate
		}
		if !httpcache.IsSet(w.Header()) {
			httpcache.Set(w.Header(), policy)
		}
	}

	switch resolved.Type {
	case "local":
		f, openErr := os.Open(resolved.Path)
		if openErr != nil {
			http.NotFound(w, r)
			return
		}
		defer f.Close()
		setFileHeaders(localFileVersion(resolved.FileID, f))
		// The zero time: http.ServeContent then neither sends nor compares
		// Last-Modified and answers conditional requests by the ETag alone.
		http.ServeContent(w, r, resolved.FileName, time.Time{}, f)
	default:
		// "s3" and any future types: proxy through the API server because
		// the S3 endpoint (e.g. garage:3900) is only reachable inside the
		// container network — browsers cannot resolve it.
		resp, fetchErr := http.Get(resolved.URL)
		if fetchErr != nil {
			// Without the address: it is only meant for this request.
			slog.Error("serveResolvedFile: fetch S3 presigned URL failed", "error", outbound.WithoutURL(fetchErr))
			http.Error(w, "upstream fetch failed", http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			slog.Error("serveResolvedFile: S3 returned non-200", "status", resp.StatusCode)
			http.Error(w, "upstream error", http.StatusBadGateway)
			return
		}
		// The object is fetched for every request; a confirmed copy only
		// saves the transfer to the browser.
		version := storedObjectVersion(resolved.FileID, resp.Header)
		setFileHeaders(version)
		if (r.Method == http.MethodGet || r.Method == http.MethodHead) && etagMatches(r.Header.Values("If-None-Match"), version) {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		if resolved.SizeBytes > 0 {
			w.Header().Set("Content-Length", strconv.FormatInt(resolved.SizeBytes, 10))
		}
		io.Copy(w, resp.Body) //nolint:errcheck
	}
}

// localFileVersion returns the ETag of the open file as it is now: its
// length and the time of its last change, to the nanosecond.
func localFileVersion(fileID string, f *os.File) string {
	fi, err := f.Stat()
	if err != nil || fileID == "" {
		return ""
	}
	return storedFileVersion(fileID, strconv.FormatInt(fi.Size(), 10), strconv.FormatInt(fi.ModTime().UnixNano(), 10))
}

// storedObjectVersion returns the ETag of an object the object store sent,
// formed from the ETag by which that store names the version it holds.
func storedObjectVersion(fileID string, upstream http.Header) string {
	stored := strings.Trim(strings.TrimPrefix(upstream.Get("ETag"), "W/"), `"`)
	if stored == "" || fileID == "" {
		return ""
	}
	return storedFileVersion(fileID, stored)
}

// storedFileVersion returns the ETag of one version of a stored file: the
// file's ID together with what tells its versions apart. The parts are
// hashed, so the value says nothing about the file.
func storedFileVersion(fileID string, state ...string) string {
	sum := sha256.Sum256([]byte(fileID + "\x00" + strings.Join(state, "\x00")))
	return `"` + hex.EncodeToString(sum[:16]) + `"`
}
