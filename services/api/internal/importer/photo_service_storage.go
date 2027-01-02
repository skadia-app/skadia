package importer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"

	"github.com/skadia-app/skadia/services/api/internal/event"
	"github.com/skadia-app/skadia/services/api/internal/importdiag"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

// afterPhotoResolution runs immediately for direct imports. Queued imports
// discard these effects on failure and apply them only after durable resolution.
func (opts PhotoProcessOptions) afterPhotoResolution(effect func()) {
	if opts.pendingResolutionEffects == nil {
		effect()
		return
	}
	*opts.pendingResolutionEffects = append(*opts.pendingResolutionEffects, effect)
}

func (s *Service) storeActivityPhotoOriginal(ctx context.Context, userID, activityID string, photoBytes []byte, meta PhotoMetadata, contentType, fileHash string, replacedFileIDs ...string) (string, error) {
	if s.ShadowFS == nil {
		return "", fmt.Errorf("shadowfs not configured")
	}
	// Photos from earlier versions can be without an activity.
	var parentType, parentID *string
	if activityID != "" {
		parentType, parentID = new("activity"), &activityID
	}
	rec, err := s.ShadowFS.Put(ctx, shadowfs.FileEntry{
		UserID:             userID,
		FileType:           "media",
		ContentType:        contentType,
		FileName:           meta.OriginalFilename,
		SizeBytes:          int64(len(photoBytes)),
		FileHash:           fileHash,
		ParentType:         parentType,
		ParentID:           parentID,
		QuotaCreditFileIDs: replacedFileIDs,
	}, bytes.NewReader(photoBytes))
	if err != nil {
		return "", err
	}
	return rec.ID, nil
}

func (s *Service) deleteStoredPhotoOriginal(ctx context.Context, userID, fileID, reason string) {
	if s.ShadowFS == nil || fileID == "" {
		return
	}
	if err := runQueuedPhotoCleanup(ctx, func(cleanupCtx context.Context) error {
		return s.ShadowFS.Delete(cleanupCtx, userID, fileID)
	}); err != nil {
		slog.Warn("importer: ShadowFS.Delete stored photo failed", "file_id", fileID, "operation", reason, "reason", importdiag.LogReason(err))
	}
}

// finalizeReplacedPhotoOriginal archives the file that was the original of a
// photo until now. Only if there is nothing left of it, its record goes away.
func (s *Service) finalizeReplacedPhotoOriginal(ctx context.Context, userID, photoID, oldFileID, newFileID string) {
	if s.ShadowFS == nil || oldFileID == "" {
		return
	}
	if err := runQueuedPhotoCleanup(ctx, func(ctx context.Context) error {
		state, err := s.checkStoredFile(ctx, userID, oldFileID, 0)
		if err != nil {
			return err
		}
		if state == shadowfs.FileMissing {
			return s.cleanupResolvedQueuedPhoto(ctx, userID, oldFileID)
		}
		return s.archivePhotoOriginal(ctx, userID, oldFileID, newFileID)
	}); err != nil {
		slog.Warn("importer: archive replaced photo original failed", "photo_id", photoID, "old_file_id", oldFileID, "new_file_id", newFileID, "reason", importdiag.LogReason(err))
	}
}

func (s *Service) archivePhotoOriginal(ctx context.Context, userID, oldFileID, newFileID string) error {
	var backend string
	if err := s.DB.Pool.QueryRow(ctx,
		`SELECT storage_backend FROM user_files WHERE id = $1 AND user_id = $2`,
		oldFileID, userID,
	).Scan(&backend); err != nil {
		return fmt.Errorf("load replaced photo original backend: %w", err)
	}
	if backend == "s3" {
		_, err := s.DB.Pool.Exec(ctx,
			`UPDATE user_files
			 SET status = 'archived', replaced_by = $1, has_sidecar = false, updated_at = NOW()
			 WHERE id = $2 AND user_id = $3`,
			newFileID, oldFileID, userID,
		)
		if err != nil {
			return fmt.Errorf("archive replaced s3 photo original: %w", err)
		}
		return nil
	}
	return s.ShadowFS.Archive(ctx, userID, oldFileID, newFileID)
}

func (s *Service) archivePreviousPhotoDerivatives(ctx context.Context, userID, photoID, fileType, replacementID string) {
	if s.ShadowFS == nil || replacementID == "" {
		return
	}
	if err := runQueuedPhotoCleanup(ctx, func(ctx context.Context) error {
		rows, err := s.DB.Pool.Query(ctx, `
			SELECT id::text
			FROM user_files
			WHERE user_id = $1 AND parent_type = 'photo' AND parent_id = $2
			  AND file_type = $3 AND status = 'active' AND id <> $4`,
			userID, photoID, fileType, replacementID,
		)
		if err != nil {
			return fmt.Errorf("list old photo derivatives: %w", err)
		}
		return s.archivePhotoDerivativeRows(ctx, rows, userID, replacementID)
	}); err != nil {
		slog.Warn("importer: archive replaced photo derivatives failed", "photo_id", photoID, "file_type", fileType, "reason", importdiag.LogReason(err))
	}
}

func (s *Service) archivePhotoDerivativeRows(ctx context.Context, rows pgx.Rows, userID, replacementID string) error {
	// Archive performs its own queries. Release the listing connection first,
	// including on scan/iteration failures, so a small pool can make progress.
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("read old photo derivatives: %w", err)
	}
	var archiveErr error
	for _, oldID := range ids {
		if err := s.ShadowFS.Archive(ctx, userID, oldID, replacementID); err != nil {
			archiveErr = errors.Join(archiveErr, fmt.Errorf("archive photo derivative %s: %w", oldID, err))
		}
	}
	return archiveErr
}

func (s *Service) publishPhotoEmbed(userID, photoID, fileID, contentType string, settings *model.EnrichmentSettings) {
	if s.PhotoEmbedPublisher == nil {
		return
	}
	clipFrames := 4
	if settings != nil && settings.VideoClipFrames > 0 {
		clipFrames = settings.VideoClipFrames
	}
	ev := event.PhotoEmbedEvent{
		PhotoID:         photoID,
		UserID:          userID,
		FileID:          fileID,
		ContentType:     contentType,
		VideoClipFrames: clipFrames,
	}
	if err := s.PhotoEmbedPublisher.PublishPhotoEmbed(ev); err != nil {
		slog.Warn("importer: publish photo embed event failed", "photo_id", photoID, "reason", importdiag.LogReason(err))
	}
}
