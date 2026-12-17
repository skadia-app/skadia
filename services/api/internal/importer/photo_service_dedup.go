package importer

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/phash"
)

func (s *Service) findActivityPhotoNearDuplicate(ctx context.Context, req activityPhotoImport) (*PhotoResult, error) {
	userID, activityID, photoBytes, meta := req.userID, req.activityID, req.photoBytes, req.meta
	fileHash, locSrc, media, enrichSettings := req.fileHash, req.locationSource, req.media, req.settings
	// 4. pHash duplicate check against existing photos for this user.
	if media.pHashOK {
		existing, err := s.DB.GetUserActivityPhotoHashes(ctx, userID)
		if err == nil && len(existing) > 0 {
			pHashThreshold := 3
			if enrichSettings != nil && enrichSettings.PhashThresholdBits > 0 {
				pHashThreshold = enrichSettings.PhashThresholdBits
			}
			hashes := make([]uint64, len(existing))
			for i, e := range existing {
				if e.PHash != nil {
					hashes[i] = uint64(*e.PHash)
				}
			}
			bestIdx, _ := phash.FindBestMatch(uint64(media.pHash), hashes, pHashThreshold)
			if bestIdx >= 0 {
				matchedPhoto := existing[bestIdx]
				// Resolution check: replace if new image is strictly larger
				newW, newH := decodePhotoDimensions(photoBytes, media.ext)
				if media.isVideo && media.videoMeta != nil && media.videoMeta.Width > 0 && media.videoMeta.Height > 0 {
					newW, newH = media.videoMeta.Width, media.videoMeta.Height
				}
				existingPixels := 0
				if matchedPhoto.Width != nil && matchedPhoto.Height != nil {
					existingPixels = *matchedPhoto.Width * *matchedPhoto.Height
				}
				newPixels := newW * newH

				if newPixels > existingPixels && existingPixels > 0 {
					slog.Info("importer: phash duplicate with higher resolution, replacing",
						"photo", matchedPhoto.ID, "old_pixels", existingPixels, "new_pixels", newPixels)

					return s.replaceActivityPhotoOriginal(ctx, replaceActivityPhotoOriginalRequest{
						userID:       userID,
						activityID:   activityIDForStoredPhoto(matchedPhoto.ActivityID, activityID),
						photoID:      matchedPhoto.ID,
						photoBytes:   photoBytes,
						meta:         meta,
						contentType:  media.contentType,
						fileHash:     fileHash,
						pHash:        media.pHash,
						width:        newW,
						height:       newH,
						locationSrc:  locSrc,
						previousFile: matchedPhoto.FileID,
						videoMeta:    media.videoMeta,
						settings:     enrichSettings,
					})
				}
				// EXIF enrichment: new photo has timestamp or GPS that the existing photo lacks.
				// Returns "duplicate_phash" so callers do not treat this as a new file import.
				if canEnrichActivityPhotoMetadata(matchedPhoto, meta, locSrc) {
					slog.Info("importer: phash duplicate, enriching with EXIF metadata", "photo", matchedPhoto.ID)
					if err := s.enrichActivityPhotoMetadata(ctx, matchedPhoto.ID, userID, meta, locSrc); err != nil {
						return nil, err
					}
					return &PhotoResult{PhotoID: matchedPhoto.ID, ActivityID: matchedPhoto.ActivityID, Status: "duplicate_phash", PHash: media.pHash}, nil
				}
				return &PhotoResult{PhotoID: matchedPhoto.ID, ActivityID: matchedPhoto.ActivityID, Status: "duplicate_phash", PHash: media.pHash}, nil
			}
		}
	}

	return nil, nil
}

func activityIDForStoredPhoto(existingActivityID, fallbackActivityID string) string {
	if existingActivityID != "" {
		return existingActivityID
	}
	return fallbackActivityID
}

func (s *Service) finalizeExactActivityPhotoDuplicate(ctx context.Context, existing *database.PhotoHashRow, userID, targetActivityID string, meta PhotoMetadata, locSrc string, opts PhotoProcessOptions) (*PhotoResult, error) {
	activityID := existing.ActivityID
	if activityID == "" && targetActivityID != "" {
		var releaseCreateGuard func()
		if opts.EnforceActivityPhotoLimit && s.ActivityPhotoCreateGuard != nil {
			var guardErr error
			releaseCreateGuard, guardErr = s.ActivityPhotoCreateGuard(ctx, userID, targetActivityID)
			if guardErr != nil {
				return nil, guardErr
			}
			if releaseCreateGuard != nil {
				defer releaseCreateGuard()
			}
		}
		if _, err := s.DB.Pool.Exec(ctx,
			`UPDATE activity_photos
			 SET activity_id = $1
			 WHERE id = $2 AND user_id = $3 AND activity_id IS NULL`,
			targetActivityID, existing.ID, userID,
		); err != nil {
			return nil, fmt.Errorf("reattach legacy exact photo duplicate: %w", err)
		}
		activityID = targetActivityID
	}
	if err := s.enrichActivityPhotoMetadata(ctx, existing.ID, userID, meta, locSrc); err != nil {
		return nil, err
	}
	return &PhotoResult{PhotoID: existing.ID, ActivityID: activityID, Status: "duplicate_exact"}, nil
}

func sanitizePhotoLocationSource(locSrc string) string {
	switch locSrc {
	case "exif", "activity_track", "manual":
		return locSrc
	default:
		return ""
	}
}

func (s *Service) enrichActivityPhotoMetadata(ctx context.Context, photoID, userID string, meta PhotoMetadata, locSrc string) error {
	if meta.TakenAt == nil && meta.Lat == nil && meta.Lng == nil && locSrc == "" {
		return nil
	}
	if _, err := s.DB.Pool.Exec(ctx,
		`UPDATE activity_photos
		 SET taken_at        = COALESCE(taken_at, $1::timestamptz),
		     lat             = COALESCE(lat, $2::double precision),
		     lng             = COALESCE(lng, $3::double precision),
		     location_source = COALESCE(location_source, NULLIF($4, ''))
		 WHERE id = $5 AND user_id = $6`,
		meta.TakenAt, meta.Lat, meta.Lng, locSrc,
		photoID, userID,
	); err != nil {
		slog.Error("importer: enrich photo metadata failed", "photo", photoID, "err", err)
		return fmt.Errorf("enrich photo metadata in DB: %w", err)
	}
	return nil
}

func canEnrichActivityPhotoMetadata(existing database.PhotoHashRow, meta PhotoMetadata, locSrc string) bool {
	return (meta.TakenAt != nil && existing.TakenAt == nil) ||
		(meta.Lat != nil && existing.Lat == nil) ||
		(meta.Lng != nil && existing.Lng == nil) ||
		(locSrc != "" && existing.LocationSource == nil)
}

func (s *Service) lockUserPhotoDedup(ctx context.Context, userID string) (func(), error) {
	conn, err := s.DB.Pool.Acquire(ctx)
	if err != nil {
		return nil, fmt.Errorf("photo dedup lock acquire connection: %w", err)
	}
	key := "activity_photo_dedup:" + userID
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock(hashtextextended($1, 0))`, key); err != nil {
		conn.Release()
		return nil, fmt.Errorf("photo dedup advisory lock: %w", err)
	}
	return func() {
		if _, err := conn.Exec(context.WithoutCancel(ctx), `SELECT pg_advisory_unlock(hashtextextended($1, 0))`, key); err != nil {
			slog.Warn("photo dedup advisory unlock failed", "user_id", userID, "error", err)
		}
		conn.Release()
	}, nil
}

func isActivityPhotoUniqueHashViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) &&
		pgErr.Code == "23505" &&
		pgErr.ConstraintName == "activity_photos_user_hash_unique"
}
