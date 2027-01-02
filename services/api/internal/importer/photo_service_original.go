package importer

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/importdiag"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

// Whoever drops a delivered photo as known, or deletes the file of a question,
// relies on another stored file. That file has to be there. If it is missing,
// the delivered one takes its place first. A file of a photo that has content is
// never deleted for this, only archived: the user may have edited it.

// checkStoredFile is the one place that decides whether a stored file can be
// relied on. A storage that cannot be asked is an error. size 0 means unknown.
func (s *Service) checkStoredFile(ctx context.Context, userID, fileID string, size int64) (shadowfs.FileState, error) {
	if s.ShadowFS == nil {
		return shadowfs.FileMissing, errors.New("no storage backend configured")
	}
	state, err := s.ShadowFS.CheckFile(ctx, userID, fileID, size)
	if err != nil {
		return shadowfs.FileMissing, fmt.Errorf("check stored photo: %w", err)
	}
	return state, nil
}

// restorePhotoOriginal stores the delivered file as the original of the same
// photo if that one is missing or has changed. replacedFileIDs are files that go
// away later and do not count towards the quota. The caller holds the photo lock.
func (s *Service) restorePhotoOriginal(ctx context.Context, userID string, photo *database.PhotoHashRow, file photoFile, replacedFileIDs []string) error {
	if state, err := s.checkStoredFile(ctx, userID, photo.FileID, file.size()); err != nil || state == shadowfs.FileIntact {
		return err
	}
	media := inspectActivityPhoto(ctx, file.data, file.source)
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("restore photo original: %w", err)
	}
	fileID, err := s.storeActivityPhotoOriginal(ctx, userID, photo.ActivityID, file.data, file.source, media.contentType, file.hash, append([]string{photo.FileID}, replacedFileIDs...)...)
	if err != nil {
		return fmt.Errorf("restore photo original: %w", err)
	}
	// The reconciliation of the storage can have removed the lost file from the
	// photo in the meantime.
	tag, err := s.DB.Pool.Exec(ctx, `
		UPDATE activity_photos SET file_id = $3
		WHERE id = $1 AND user_id = $2 AND (file_id IS NULL OR file_id::text = $4)`,
		photo.ID, userID, fileID, photo.FileID)
	if err == nil && tag.RowsAffected() == 0 {
		err = errors.New("photo is gone")
	}
	if err != nil {
		s.deleteStoredPhotoOriginal(ctx, userID, fileID, "restore photo rollback")
		return fmt.Errorf("restore photo original: %w", err)
	}
	slog.Info("importer: photo original restored", "photo_id", photo.ID)
	s.finalizeReplacedPhotoOriginal(ctx, userID, photo.ID, photo.FileID, fileID)
	photo.FileID = fileID
	s.restorePhotoRenditions(ctx, userID, photo, file, media)
	return nil
}

// restorePhotoRenditions makes the thumbnail and preview that went missing with
// the original. As for a new photo, one that fails is only logged.
func (s *Service) restorePhotoRenditions(ctx context.Context, userID string, photo *database.PhotoHashRow, file photoFile, media activityPhotoMedia) {
	settings, err := s.DB.GetEnrichmentSettings(ctx, userID)
	if err != nil {
		slog.Warn("importer: get enrichment settings failed", "reason", importdiag.LogReason(err))
	}
	durationS := 0.0
	if media.videoMeta != nil {
		durationS = media.videoMeta.DurationS
	}
	for _, kind := range []PhotoRendition{PhotoThumb, PhotoPreview} {
		if err := func() error {
			if usable, err := s.hasPhotoRendition(ctx, userID, photo.ID, kind); err != nil || usable {
				return err
			}
			rendered, err := renderPhoto(ctx, kind, file.data, media.contentType, media.ext, durationS, settings)
			if err != nil {
				return err
			}
			return s.storePhotoRendition(ctx, userID, photo.ID, photo.FileID, file.hash, kind, rendered)
		}(); err != nil {
			slog.Warn("importer: restore photo rendition failed", "photo_id", photo.ID, "kind", kind, "reason", importdiag.LogReason(err))
		}
	}
}

func (s *Service) hasPhotoRendition(ctx context.Context, userID, photoID string, kind PhotoRendition) (bool, error) {
	rows, err := s.DB.Pool.Query(ctx, `
		SELECT id::text FROM user_files
		WHERE user_id = $1 AND parent_type = 'photo' AND parent_id = $2 AND file_type = $3 AND status = 'active'`,
		userID, photoID, string(kind))
	if err != nil {
		return false, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return false, err
	}
	for _, id := range ids {
		if state, err := s.checkStoredFile(ctx, userID, id, 0); err != nil || state == shadowfs.FileIntact {
			return err == nil, err
		}
	}
	return false, nil
}
