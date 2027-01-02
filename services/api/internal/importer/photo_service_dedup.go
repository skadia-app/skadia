package importer

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/phash"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

func (s *Service) findActivityPhotoNearDuplicate(ctx context.Context, req activityPhotoImport) (*PhotoResult, error) {
	userID, photoBytes := req.userID, req.file.data
	fileHash, media, enrichSettings := req.file.hash, req.media, req.settings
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
				// A photo on another activity only looks similar.
				holder := req.target
				if holder != nil && holder.id != matchedPhoto.ActivityID {
					holder = nil
				}
				details, err := s.photoDetails(ctx, userID, holder, req.file, matchedPhoto)
				if err != nil {
					return nil, err
				}
				// Resolution check: replace if new image is strictly larger
				newW, newH := decodePhotoDimensions(ctx, photoBytes, media.ext)
				if err := ctx.Err(); err != nil {
					return nil, fmt.Errorf("inspect duplicate dimensions: %w", err)
				}
				if media.isVideo && media.videoMeta != nil && media.videoMeta.Width > 0 && media.videoMeta.Height > 0 {
					newW, newH = media.videoMeta.Width, media.videoMeta.Height
				}
				existingPixels := 0
				if matchedPhoto.Width != nil && matchedPhoto.Height != nil {
					existingPixels = *matchedPhoto.Width * *matchedPhoto.Height
				}
				newPixels := newW * newH

				larger := newPixels > existingPixels && existingPixels > 0
				lost := false
				if !larger {
					// A file of another size is still the one the user has.
					state, err := s.checkStoredFile(ctx, userID, matchedPhoto.FileID, 0)
					if err != nil {
						return nil, err
					}
					lost = state == shadowfs.FileMissing
				}
				if larger || lost {
					slog.Info("importer: phash duplicate with higher resolution or without original, replacing", "photo", matchedPhoto.ID, "lost", lost, "old_pixels", existingPixels, "new_pixels", newPixels)

					return s.replaceActivityPhotoOriginal(ctx, replaceActivityPhotoOriginalRequest{
						userID:       userID,
						activityID:   matchedPhoto.ActivityID,
						photoID:      matchedPhoto.ID,
						photoBytes:   photoBytes,
						meta:         req.file.source,
						contentType:  media.contentType,
						fileHash:     fileHash,
						pHash:        media.pHash,
						width:        newW,
						height:       newH,
						details:      details,
						previousFile: matchedPhoto.FileID,
						lost:         lost,
						videoMeta:    media.videoMeta,
						settings:     enrichSettings,
						opts:         req.opts,
					})
				}
				if err := fillPhotoDetails(ctx, s.DB.Pool, userID, matchedPhoto.ID, details); err != nil {
					return nil, err
				}
				// Returns "duplicate_phash" so callers do not treat this as a new file import.
				return &PhotoResult{PhotoID: matchedPhoto.ID, ActivityID: matchedPhoto.ActivityID, Status: "duplicate_phash", PHash: media.pHash}, nil
			}
		}
	}

	return nil, nil
}

// finalizeExactActivityPhotoDuplicate adds what the file and its source say to
// the photo the user already has of it. The photo stays on its activity unless
// it has none or the service lists it for another leg of its recording.
// Its original is stored again if it is missing or has changed.
func (s *Service) finalizeExactActivityPhotoDuplicate(ctx context.Context, existing *database.PhotoHashRow, userID string, target *photoHolder, file photoFile, opts PhotoProcessOptions) (*PhotoResult, error) {
	if err := s.restorePhotoOriginal(ctx, userID, existing, file, opts.replacedFileIDs); err != nil {
		return nil, err
	}
	if existing.ActivityID == "" && target != nil {
		return s.reattachActivityPhoto(ctx, existing, userID, target, file, opts)
	}
	holder, moved := target, false
	if target == nil || target.id != existing.ActivityID {
		if target != nil && opts.ListedByService {
			var err error
			if moved, err = s.DB.MoveImportedPhotoToLeg(ctx, userID, existing.ID, target.id, file.source.OriginalFilename); err != nil {
				return nil, err
			}
		}
		if !moved {
			var err error
			if holder, err = s.photoHolder(ctx, userID, existing.ActivityID); err != nil {
				return nil, err
			}
		}
	}
	if holder != nil {
		// The time zone of its activity counts, however the file got here.
		holder.foundByTime = false
	}
	details, err := s.photoDetails(ctx, userID, holder, file, *existing)
	if err != nil {
		return nil, err
	}
	if err := fillPhotoDetails(ctx, s.DB.Pool, userID, existing.ID, details); err != nil {
		return nil, err
	}
	result := &PhotoResult{PhotoID: existing.ID, Status: "duplicate_exact", Moved: moved}
	if holder != nil {
		result.ActivityID = holder.id
	}
	return result, nil
}

// reattachActivityPhoto puts a photo that lost its activity on the target.
func (s *Service) reattachActivityPhoto(ctx context.Context, existing *database.PhotoHashRow, userID string, target *photoHolder, file photoFile, opts PhotoProcessOptions) (*PhotoResult, error) {
	if opts.EnforceActivityPhotoLimit && s.ActivityPhotoCreateGuard != nil {
		releaseCreateGuard, err := s.ActivityPhotoCreateGuard(ctx, userID, target.id)
		if err != nil {
			return nil, err
		}
		if releaseCreateGuard != nil {
			defer releaseCreateGuard()
		}
	}
	details, err := s.photoDetails(ctx, userID, target, file, *existing)
	if err != nil {
		return nil, err
	}
	// Persist the attachment and metadata together, so failed enrichment
	// cannot leave a legacy photo attached after the import returns an error.
	if err := pgx.BeginFunc(ctx, s.DB.Pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx,
			`UPDATE activity_photos SET activity_id = $1 WHERE id = $2 AND user_id = $3 AND activity_id IS NULL`,
			target.id, existing.ID, userID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return pgx.ErrNoRows
		}
		return fillPhotoDetails(ctx, tx, userID, existing.ID, details)
	}); err != nil {
		return nil, fmt.Errorf("reattach legacy exact photo duplicate: %w", err)
	}
	return &PhotoResult{PhotoID: existing.ID, ActivityID: target.id, Status: "duplicate_exact"}, nil
}

func isActivityPhotoUniqueHashViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) &&
		pgErr.Code == "23505" &&
		pgErr.ConstraintName == "activity_photos_user_hash_unique"
}
