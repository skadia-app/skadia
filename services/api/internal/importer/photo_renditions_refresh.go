package importer

import (
	"bytes"
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

// RefreshPhotoRendition makes the thumbnail or preview of a stored photo anew,
// with the current settings of its owner, and removes the one it replaces. A
// photo without a file, or one that disappears or changes meanwhile, is left
// alone: whoever replaces a photo stores its copies too.
func (s *Service) RefreshPhotoRendition(ctx context.Context, userID, photoID string, kind PhotoRendition) error {
	photo, err := s.DB.GetActivityPhoto(ctx, photoID, userID)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && photo.FileID == nil {
		return nil
	}
	if err != nil {
		return fmt.Errorf("load photo: %w", err)
	}
	settings, err := s.DB.GetEnrichmentSettings(ctx, userID)
	if err != nil {
		return fmt.Errorf("load settings: %w", err)
	}
	rendered, err := s.renderStoredPhoto(ctx, userID, &photo, kind, settings)
	if err != nil {
		if same, checkErr := s.photoHasFile(ctx, userID, photoID, *photo.FileID); checkErr == nil && !same {
			return nil // The file went away together with the photo.
		}
		return fmt.Errorf("make %s: %w", kind, err)
	}

	// Rendering needs no lock. Storing does, or a replacement of the photo in
	// between would end up with a copy of the old picture.
	ctx, finish, err := startPhotoProcessing(ctx, userID, s.lockUserPhotoDedup)
	if err != nil {
		return err
	}
	defer finish()
	sourceKey := *photo.FileID
	if photo.FileHash != nil && *photo.FileHash != "" {
		sourceKey = *photo.FileHash
	}
	return s.storePhotoRendition(ctx, userID, photoID, *photo.FileID, sourceKey, kind, rendered)
}

// storePhotoRendition stores a copy made from the given original and removes the
// ones it replaces. rendered is nil if the original serves as this copy. It does
// nothing if the photo has another original now. The caller holds the photo lock.
func (s *Service) storePhotoRendition(ctx context.Context, userID, photoID, fileID, sourceKey string, kind PhotoRendition, rendered []byte) error {
	if same, err := s.photoHasFile(ctx, userID, photoID, fileID); err != nil || !same {
		return err
	}
	newID := ""
	if rendered != nil {
		entry := shadowfs.PhotoDerivative(userID, photoID, sourceKey, string(kind), rendered)
		// The same content must not lead to the record of an archived copy.
		entry.DistinctUpload = true
		rec, err := s.ShadowFS.Put(ctx, entry, bytes.NewReader(rendered))
		if err != nil {
			return fmt.Errorf("store %s: %w", kind, err)
		}
		newID = rec.ID
		// Deleting a photo takes no lock and may have looked for copies before
		// this one was stored.
		if same, err := s.photoHasFile(ctx, userID, photoID, fileID); err != nil || !same {
			return errors.Join(err, runQueuedPhotoCleanup(ctx, func(ctx context.Context) error {
				return s.ShadowFS.Delete(ctx, userID, newID)
			}))
		}
	}
	return s.deletePhotoRenditionsExcept(ctx, userID, photoID, kind, newID)
}

// renderStoredPhoto has the time limit of an import, so that one file cannot
// hold up all others.
func (s *Service) renderStoredPhoto(ctx context.Context, userID string, photo *model.ActivityPhoto, kind PhotoRendition, settings *model.EnrichmentSettings) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, photoProcessingTimeout)
	defer cancel()
	data, err := s.readStoredPhoto(ctx, userID, *photo.FileID)
	if err != nil {
		return nil, err
	}
	durationS := 0.0
	if photo.DurationS != nil {
		durationS = *photo.DurationS
	}
	return renderPhoto(ctx, kind, data, photo.ContentType, fileExtFromContentType(photo.ContentType, photo.OriginalFilename), durationS, settings)
}

func (s *Service) photoHasFile(ctx context.Context, userID, photoID, fileID string) (bool, error) {
	photo, err := s.DB.GetActivityPhoto(ctx, photoID, userID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("reload photo: %w", err)
	}
	return photo.FileID != nil && *photo.FileID == fileID, nil
}

func (s *Service) deletePhotoRenditionsExcept(ctx context.Context, userID, photoID string, kind PhotoRendition, keepID string) error {
	rows, err := s.DB.Pool.Query(ctx, `
		SELECT id::text FROM user_files
		WHERE user_id = $1 AND parent_type = 'photo' AND parent_id = $2
		  AND file_type = $3 AND status = 'active' AND id::text <> $4`,
		userID, photoID, string(kind), keepID)
	if err != nil {
		return fmt.Errorf("list replaced %s: %w", kind, err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("list replaced %s: %w", kind, err)
	}
	for _, id := range ids {
		if delErr := s.ShadowFS.Delete(ctx, userID, id); delErr != nil {
			err = errors.Join(err, fmt.Errorf("delete replaced %s: %w", kind, delErr))
		}
	}
	return err
}
