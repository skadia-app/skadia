package handler

import (
	"bytes"
	"context"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"log/slog"
	"net/http"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/database/dbaccount"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/imageutil"
	"github.com/skadia-app/skadia/services/api/internal/phash"
)

// StartPhashBackfill computes pHash for all photos of the authenticated user
// that currently have no pHash stored.
//
// POST /api/v1/admin/phash-backfill
func (h *Handler) StartPhashBackfill(w http.ResponseWriter, r *http.Request) {
	userID, ok := httputil.RequireUserID(w, r)
	if !ok {
		return
	}

	// Check whether a phash_backfill job is already running for this user.
	var alreadyRunning bool
	err := h.DB.Pool.QueryRow(r.Context(),
		`SELECT EXISTS(SELECT 1 FROM background_jobs WHERE user_id = $1 AND job_type = 'phash_backfill' AND status IN ('pending', 'running'))`,
		userID).Scan(&alreadyRunning)
	if err != nil {
		slog.Error("phash backfill: check active job failed", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to check active jobs", r.URL.Path)
		return
	}
	if alreadyRunning {
		httputil.WriteJSON(w, http.StatusOK, map[string]string{"status": "already_running"})
		return
	}

	// Load photos without pHash.
	photos, err := h.DB.PhotosWithoutPHash(r.Context(), userID)
	if err != nil {
		slog.Error("phash backfill: failed to list photos", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to list photos", r.URL.Path)
		return
	}

	if len(photos) == 0 {
		httputil.WriteJSON(w, http.StatusOK, map[string]any{"status": "ok", "processed": 0})
		return
	}

	if h.ShadowFS == nil {
		httputil.WriteJSON(w, http.StatusOK, map[string]any{"status": "ok", "processed": 0})
		return
	}

	jobID, err := h.registerJob(r.Context(), userID, "phash_backfill", nil, nil, int64(len(photos)))
	if err != nil {
		slog.Error("phash backfill: failed to create background job", "error", err)
		httputil.WriteError(w, http.StatusInternalServerError, "Internal Error", "failed to create job", r.URL.Path)
		return
	}

	h.goDetachedJob(r.Context(), jobID, "phash_backfill", userID, func(ctx context.Context) {
		jobs := dbaccount.System(ctx, dbaccount.Jobs)
		processed := int64(0)
		anyFailed := false

		// downloadPhoto reads photo data via ShadowFS.
		downloadPhoto := func(photo database.BackfillPhotoRow) ([]byte, error) {
			if h.ShadowFS != nil && photo.FileID != "" {
				rc, getErr := h.ShadowFS.Get(ctx, userID, photo.FileID)
				if getErr == nil {
					d, readErr := io.ReadAll(rc)
					rc.Close()
					if readErr == nil {
						return d, nil
					}
					return nil, fmt.Errorf("ShadowFS read failed for photo %s: %w", photo.ID, readErr)
				}
				return nil, fmt.Errorf("ShadowFS.Get failed for photo %s: %w", photo.ID, getErr)
			}
			return nil, fmt.Errorf("no storage available for photo %s", photo.ID)
		}

		for _, photo := range photos {
			if photo.FileID == "" {
				slog.Warn("phash backfill: photo has no file_id, skipping", "photo_id", photo.ID)
				processed++
				_ = h.DB.UpdateBackgroundJobProgress(jobs, jobID, processed)
				continue
			}

			data, err := downloadPhoto(photo)
			if err != nil {
				slog.Warn("phash backfill: download failed", "photo_id", photo.ID, "error", err)
				anyFailed = true
				processed++
				_ = h.DB.UpdateBackgroundJobProgress(jobs, jobID, processed)
				continue
			}

			// pHash computation.
			var hashVal uint64
			var hashErr error
			ext := fileExtForContentType(photo.ContentType, photo.OriginalFilename)

			if photo.IsVideo {
				durationS := 0.0
				if photo.DurationS != nil {
					durationS = *photo.DurationS
				}
				hashVal, hashErr = phash.ComputeVideoHash(data, durationS)
			} else {
				hashVal, hashErr = phash.ComputeFromBytes(data)
				if hashErr != nil {
					hashVal, hashErr = phash.ComputeViaFFmpegWithExt(data, ext)
				}
			}

			if hashErr != nil {
				slog.Warn("phash backfill: compute failed", "photo_id", photo.ID, "is_video", photo.IsVideo, "error", hashErr)
				anyFailed = true
			} else {
				if err := h.DB.UpdateActivityPhotoPHash(ctx, photo.ID, int64(hashVal)); err != nil {
					slog.Warn("phash backfill: db update pHash failed", "photo_id", photo.ID, "error", err)
					anyFailed = true
				}
			}

			// Dimensions backfill: use already-downloaded data if width is NULL
			if photo.Width == nil && !photo.IsVideo {
				if w, ht := backfillPhotoDimensions(data, ext); w > 0 && ht > 0 {
					if err := h.DB.UpdateActivityPhotoDimensions(ctx, photo.ID, w, ht); err != nil {
						slog.Warn("phash backfill: db update dimensions failed", "photo_id", photo.ID, "error", err)
						anyFailed = true
					}
				} else {
					slog.Warn("phash backfill: image decode failed for dimensions", "photo_id", photo.ID)
				}
			}

			processed++
			_ = h.DB.UpdateBackgroundJobProgress(jobs, jobID, processed)
		}

		_ = h.DB.CompleteBackgroundJob(jobs, jobID, anyFailed, "")
		slog.Info("phash backfill: completed", "user_id", userID, "job_id", jobID, "processed", processed, "any_failed", anyFailed)
	})

	httputil.WriteJSON(w, http.StatusAccepted, map[string]any{
		"job_id": jobID,
		"queued": len(photos),
	})
}

func backfillPhotoDimensions(data []byte, ext string) (int, int) {
	if img, _, err := image.Decode(bytes.NewReader(data)); err == nil {
		return img.Bounds().Dx(), img.Bounds().Dy()
	}
	if meta, err := imageutil.ProbeMedia(data, ext); err == nil && meta.Width > 0 && meta.Height > 0 {
		return meta.Width, meta.Height
	}
	return 0, 0
}
