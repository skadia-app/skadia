package importer

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/imageutil"
	"github.com/skadia-app/skadia/services/api/internal/importdiag"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

type replaceActivityPhotoOriginalRequest struct {
	userID       string
	activityID   string
	photoID      string
	photoBytes   []byte
	meta         PhotoMetadata
	contentType  string
	fileHash     string
	replacedHash string
	pHash        int64
	width        int
	height       int
	locationSrc  string
	previousFile string
	videoMeta    *imageutil.VideoMeta
	settings     *model.EnrichmentSettings
	opts         PhotoProcessOptions
	thumbData    []byte
	previewData  []byte
}

func (s *Service) replaceActivityPhotoOriginal(ctx context.Context, req replaceActivityPhotoOriginalRequest) (*PhotoResult, error) {
	ctx, cancel := context.WithTimeout(ctx, photoProcessingTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	videoMeta := req.videoMeta
	if videoMeta == nil && strings.HasPrefix(req.contentType, "video/") {
		if vm, err := imageutil.ProbeMediaContext(ctx, req.photoBytes, fileExtFromContentType(req.contentType, req.meta.OriginalFilename)); err == nil {
			videoMeta = &vm
		} else {
			slog.Warn("importer: ffprobe replacement failed", "reason", importdiag.LogReason(err))
		}
	}

	// Generate before changing the original, so cancellation cannot commit a
	// replacement whose prepared derivatives have already been discarded.
	req.thumbData, req.previewData = buildActivityPhotoDerivatives(ctx, req.photoBytes, req.contentType, fileExtFromContentType(req.contentType, req.meta.OriginalFilename), videoMeta, req.settings)
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("prepare replacement derivatives: %w", err)
	}

	tx, err := s.DB.Pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("replace photo begin tx: %w", err)
	}
	defer tx.Rollback(ctx)

	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "activity_photo:"+req.photoID); err != nil {
		return nil, fmt.Errorf("replace photo advisory lock: %w", err)
	}

	var currentFileID string
	var currentWidth, currentHeight *int
	if err := tx.QueryRow(ctx,
		`SELECT COALESCE(file_id::text, ''), COALESCE(file_hash, ''), width, height
		 FROM activity_photos
		 WHERE id = $1 AND user_id = $2
		 FOR UPDATE`,
		req.photoID, req.userID,
	).Scan(&currentFileID, &req.replacedHash, &currentWidth, &currentHeight); err != nil {
		return nil, fmt.Errorf("replace photo reload: %w", err)
	}

	currentPixels := 0
	if currentWidth != nil && currentHeight != nil {
		currentPixels = *currentWidth * *currentHeight
	}
	newPixels := req.width * req.height
	if currentPixels > 0 && newPixels <= currentPixels {
		if _, err := tx.Exec(ctx,
			`UPDATE activity_photos
			 SET taken_at        = COALESCE(taken_at, $1::timestamptz),
			     lat             = COALESCE(lat, $2::double precision),
			     lng             = COALESCE(lng, $3::double precision),
			     location_source = COALESCE(location_source, NULLIF($4, ''))
			 WHERE id = $5 AND user_id = $6`,
			req.meta.TakenAt, req.meta.Lat, req.meta.Lng, req.locationSrc,
			req.photoID, req.userID,
		); err != nil {
			return nil, fmt.Errorf("replace photo fallback EXIF update: %w", err)
		}
		if err := tx.Commit(ctx); err != nil {
			return nil, fmt.Errorf("replace photo fallback commit: %w", err)
		}
		return &PhotoResult{PhotoID: req.photoID, ActivityID: req.activityID, Status: "duplicate_phash", PHash: req.pHash}, nil
	}

	oldFileID := currentFileID
	if oldFileID == "" {
		oldFileID = req.previousFile
	}
	newFileID, err := s.storeActivityPhotoOriginal(ctx, req.userID, req.activityID, req.photoBytes, req.meta, req.contentType, req.fileHash, oldFileID)
	if err != nil {
		return nil, fmt.Errorf("replace photo store original: %w", err)
	}
	cleanupNew := true
	defer func() {
		if cleanupNew {
			s.deleteStoredPhotoOriginal(ctx, req.userID, newFileID, "replace photo rollback")
		}
	}()

	durationS := req.meta.DurationS
	videoWidth := req.meta.VideoWidth
	videoHeight := req.meta.VideoHeight
	if videoMeta != nil {
		durationS = &videoMeta.DurationS
		videoWidth = &videoMeta.Width
		videoHeight = &videoMeta.Height
	}

	if _, err := tx.Exec(ctx,
		`UPDATE activity_photos
			 SET file_id = $1,
			     file_size_bytes = $2,
			     file_hash = $3,
			     width = $4,
			     height = $5,
			     phash = $6,
			     original_filename = $7,
			     content_type = $8,
			     is_video = $9,
			     duration_s = $10,
			     video_width = $11,
			     video_height = $12,
			     clip_embedding = NULL,
			     clip_embedding_error = NULL,
			     clip_embedding_error_file_id = NULL,
			     clip_embedding_error_file_updated_at = NULL,
			     taken_at        = COALESCE(taken_at, $13::timestamptz),
			     lat             = COALESCE(lat, $14::double precision),
			     lng             = COALESCE(lng, $15::double precision),
			     location_source = COALESCE(location_source, NULLIF($16, ''))
			 WHERE id = $17 AND user_id = $18`,
		newFileID, int64(len(req.photoBytes)), req.fileHash, req.width, req.height, req.pHash,
		req.meta.OriginalFilename, req.contentType, strings.HasPrefix(req.contentType, "video/"),
		durationS, videoWidth, videoHeight,
		req.meta.TakenAt, req.meta.Lat, req.meta.Lng, req.locationSrc,
		req.photoID, req.userID,
	); err != nil {
		return nil, fmt.Errorf("replace photo metadata in DB: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("replace photo commit: %w", err)
	}
	cleanupNew = false

	// Keep originals and derivatives usable for failed queue acknowledgements.
	req.opts.afterPhotoResolution(func() {
		if err := s.finishReplacedPhotoStorage(ctx, req, oldFileID, newFileID); err != nil {
			slog.Warn("importer: replacement photo storage incomplete", "photo_id", req.photoID, "reason", importdiag.LogReason(err))
		}
		s.publishPhotoEmbed(req.userID, req.photoID, newFileID, req.contentType, req.settings)
	})

	return &PhotoResult{PhotoID: req.photoID, ActivityID: req.activityID, Status: "replaced", PHash: req.pHash}, nil
}

func (s *Service) finishReplacedPhotoStorage(ctx context.Context, req replaceActivityPhotoOriginalRequest, oldFileID, newFileID string) error {
	return runQueuedPhotoCleanup(ctx, func(ctx context.Context) error {
		// The smaller file is no longer stored, but the user need not place it again.
		if req.replacedHash != "" {
			if err := s.DB.IgnoreImportPhoto(ctx, req.userID, req.replacedHash); err != nil {
				slog.Warn("importer: ignore replaced photo failed", "photo_id", req.photoID, "reason", importdiag.LogReason(err))
			}
		}
		if oldFileID != "" && oldFileID != newFileID && s.ShadowFS != nil {
			if err := s.finalizeReplacedPhotoOriginal(ctx, req.userID, oldFileID, newFileID); err != nil {
				slog.Warn("importer: archive replaced photo original failed", "photo_id", req.photoID, "old_file_id", oldFileID, "new_file_id", newFileID, "reason", importdiag.LogReason(err))
			}
		}

		if err := ctx.Err(); err != nil {
			return err
		}
		thumbID, previewID := s.storeActivityPhotoDerivatives(ctx, req.userID, req.photoID, req.fileHash, req.thumbData, req.previewData)
		s.archivePreviousPhotoDerivatives(ctx, req.userID, req.photoID, "thumb", thumbID)
		s.archivePreviousPhotoDerivatives(ctx, req.userID, req.photoID, "preview", previewID)

		return nil
	})
}
