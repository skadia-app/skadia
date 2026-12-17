package importer

import (
	"bytes"
	"context"
	"fmt"
	"github.com/skadia-app/skadia/services/api/internal/event"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
	"log/slog"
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

func (s *Service) storeActivityPhotoOriginal(ctx context.Context, userID, activityID string, photoBytes []byte, meta PhotoMetadata, contentType, fileHash, quotaCreditFileID string) (string, error) {
	if s.ShadowFS == nil {
		return "", fmt.Errorf("shadowfs not configured")
	}
	parentType := "activity"
	parentID := activityID
	rec, err := s.ShadowFS.Put(ctx, shadowfs.FileEntry{
		UserID:            userID,
		FileType:          "media",
		ContentType:       contentType,
		FileName:          meta.OriginalFilename,
		SizeBytes:         int64(len(photoBytes)),
		FileHash:          fileHash,
		ParentType:        &parentType,
		ParentID:          &parentID,
		QuotaCreditFileID: quotaCreditFileID,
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
	if err := s.ShadowFS.Delete(context.WithoutCancel(ctx), userID, fileID); err != nil {
		slog.Warn("importer: ShadowFS.Delete stored photo failed", "file_id", fileID, "reason", reason, "err", err)
	}
}

func (s *Service) finalizeReplacedPhotoOriginal(ctx context.Context, userID, oldFileID, newFileID string) error {
	if s.ShadowFS == nil || oldFileID == "" {
		return nil
	}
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
	return s.ShadowFS.Archive(context.WithoutCancel(ctx), userID, oldFileID, newFileID)
}

func (s *Service) archivePreviousPhotoDerivatives(ctx context.Context, userID, photoID, fileType, replacementID string) {
	if s.ShadowFS == nil || replacementID == "" {
		return
	}
	rows, err := s.DB.Pool.Query(ctx, `
		SELECT id::text
		FROM user_files
		WHERE user_id = $1 AND parent_type = 'photo' AND parent_id = $2
		  AND file_type = $3 AND status = 'active' AND id <> $4`,
		userID, photoID, fileType, replacementID,
	)
	if err != nil {
		slog.Warn("importer: list old photo derivatives failed", "photo_id", photoID, "file_type", fileType, "err", err)
		return
	}
	defer rows.Close()
	for rows.Next() {
		var oldID string
		if err := rows.Scan(&oldID); err != nil {
			continue
		}
		if err := s.ShadowFS.Archive(ctx, userID, oldID, replacementID); err != nil {
			slog.Warn("importer: archive replaced photo derivative failed", "photo_id", photoID, "file_type", fileType, "old_file_id", oldID, "new_file_id", replacementID, "err", err)
		}
	}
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
		slog.Warn("importer: publish photo embed event failed", "photo_id", photoID, "err", err)
	}
}
