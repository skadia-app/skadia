package importer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/imageutil"
	"github.com/skadia-app/skadia/services/api/internal/importdiag"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

const mediaBucket = "skadia-media"

// ProcessPhoto centralizes all photo import logic: SHA256 exact dedup, pHash near-duplicate
// detection, thumbnail/preview generation, S3 upload, and DB insertion.
// It mirrors the logic of handler.UploadActivityPhoto but accepts raw bytes + PhotoMetadata
// instead of an HTTP request.
func (s *Service) ProcessPhoto(ctx context.Context, userID, activityID string, photoBytes []byte, meta PhotoMetadata) (*PhotoResult, error) {
	return s.ProcessPhotoWithOptions(ctx, userID, activityID, photoBytes, meta, PhotoProcessOptions{})
}

func (s *Service) ProcessPhotoWithOptions(ctx context.Context, userID, activityID string, photoBytes []byte, meta PhotoMetadata, opts PhotoProcessOptions) (*PhotoResult, error) {
	return s.processPhotoFile(ctx, userID, activityID, readPhotoFile(photoBytes, meta), opts)
}

func (s *Service) processPhotoFile(ctx context.Context, userID, activityID string, file photoFile, opts PhotoProcessOptions) (*PhotoResult, error) {
	ctx, finish, err := startPhotoProcessing(ctx, userID, s.lockUserPhotoDedup)
	if err != nil {
		return nil, err
	}
	defer finish()
	return s.processPhotoWithOptionsLocked(ctx, userID, activityID, file, opts)
}

// processPhotoWithOptionsLocked requires the user's photo dedup lock. Queue
// resolution keeps that lock until its mutation is either accepted or undone.
func (s *Service) processPhotoWithOptionsLocked(ctx context.Context, userID, activityID string, file photoFile, opts PhotoProcessOptions) (*PhotoResult, error) {
	hashArr := sha256.Sum256(file.data)
	fileHash := hex.EncodeToString(hashArr[:])
	result, err := s.processHashedPhoto(ctx, userID, activityID, file, fileHash, opts)
	if err != nil {
		return nil, err
	}
	switch result.Status {
	case "created", "replaced", "duplicate_exact":
		// The photo is on an activity now, so an earlier discard no longer counts.
		// A discard during a queue assignment undoes the assignment and stays.
		opts.afterPhotoResolution(func() {
			if err := runQueuedPhotoCleanup(ctx, func(ctx context.Context) error {
				return s.DB.UnignoreImportPhoto(ctx, userID, fileHash)
			}); err != nil {
				slog.Warn("importer: clear discarded photo failed", "reason", importdiag.LogReason(err))
			}
		})
	}
	return result, nil
}

func (s *Service) processHashedPhoto(ctx context.Context, userID, activityID string, file photoFile, fileHash string, opts PhotoProcessOptions) (*PhotoResult, error) {
	target, err := s.photoHolder(ctx, userID, activityID)
	if err != nil {
		return nil, err
	}
	if target != nil {
		target.foundByTime = opts.FoundByTime
	}

	// Load enrichment settings once — used for pHash threshold, preview size, and clip frames.
	enrichSettings, err := s.DB.GetEnrichmentSettings(ctx, userID)
	if err != nil {
		slog.Warn("ProcessPhoto: get enrichment settings failed", "reason", importdiag.LogReason(err))
	}

	// 1. SHA256 exact dedup
	if existing, err := s.DB.GetActivityPhotoByHash(ctx, userID, fileHash); err == nil && existing != nil {
		return s.finalizeExactActivityPhotoDuplicate(ctx, existing, userID, target, file, opts)
	} else if err != nil {
		return nil, fmt.Errorf("lookup exact activity photo duplicate: %w", err)
	}

	media := inspectActivityPhoto(ctx, file.data, file.source)
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("inspect activity photo: %w", err)
	}
	req := activityPhotoImport{
		userID: userID, target: target, file: file, opts: opts,
		fileHash: fileHash, media: media, settings: enrichSettings,
	}

	if result, err := s.findActivityPhotoNearDuplicate(ctx, req); result != nil || err != nil {
		return result, err
	}
	return s.createActivityPhoto(ctx, req)
}

type activityPhotoImport struct {
	userID   string
	target   *photoHolder // nil for a photo without an activity
	file     photoFile
	opts     PhotoProcessOptions
	fileHash string
	media    activityPhotoMedia
	settings *model.EnrichmentSettings
}

func (req activityPhotoImport) activityID() string {
	if req.target == nil {
		return ""
	}
	return req.target.id
}

func (s *Service) createActivityPhoto(ctx context.Context, req activityPhotoImport) (*PhotoResult, error) {
	userID, activityID, photoBytes, meta, opts := req.userID, req.activityID(), req.file.data, req.file.source, req.opts
	fileHash, media, enrichSettings := req.fileHash, req.media, req.settings
	// 5. No duplicate — insert new photo.
	var releaseCreateGuard func()
	if opts.EnforceActivityPhotoLimit && s.ActivityPhotoCreateGuard != nil && activityID != "" {
		var guardErr error
		releaseCreateGuard, guardErr = s.ActivityPhotoCreateGuard(ctx, userID, activityID)
		if guardErr != nil {
			return nil, guardErr
		}
		if releaseCreateGuard != nil {
			defer releaseCreateGuard()
		}
	}

	thumbData, previewData := buildNewActivityPhotoDerivatives(ctx, photoBytes, meta, media, enrichSettings)

	// Decode image dimensions for width/height columns
	var imgWidth, imgHeight int
	if !media.isVideo {
		imgWidth, imgHeight = decodePhotoDimensions(ctx, photoBytes, media.ext)
	} else if media.videoMeta != nil {
		imgWidth = media.videoMeta.Width
		imgHeight = media.videoMeta.Height
	}

	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("prepare activity photo: %w", err)
	}
	details, err := s.photoDetails(ctx, userID, req.target, req.file, database.PhotoHashRow{})
	if err != nil {
		return nil, err
	}

	// S3 paths
	s3KeyPreview := ""
	s3Key := fmt.Sprintf("activity-photos/%s/%s%s", userID, fileHash, media.ext)
	s3KeyThumb := fmt.Sprintf("activity-photos/%s/%s_thumb.jpg", userID, fileHash)

	shadowFileID, storeErr := s.storeActivityPhotoOriginal(ctx, userID, activityID, photoBytes, meta, media.contentType, fileHash, opts.NetStorageFileID)
	if storeErr != nil {
		slog.Warn("importer: ShadowFS.Put photo failed", "reason", importdiag.LogReason(storeErr))
		return nil, fmt.Errorf("store activity photo original: %w", storeErr)
	}

	// Thumb/preview are stored via ShadowFS after DB insert (see below)
	// so we can use parent_type='photo' with the photo ID. Legacy S3 paths
	// are still computed for the DB model but no longer uploaded.
	if thumbData == nil {
		s3KeyThumb = s3Key
	}
	if previewData != nil {
		s3KeyPreview = fmt.Sprintf("activity-photos/%s/%s_preview.jpg", userID, fileHash)
	}

	photo := newActivityPhotoRecord(req, details, shadowFileID, imgWidth, imgHeight)
	photo.S3Key, photo.S3KeyThumb, photo.S3KeyPreview = s3Key, s3KeyThumb, s3KeyPreview

	saved, err := s.DB.InsertActivityPhoto(ctx, photo)
	if err != nil {
		s.deleteStoredPhotoOriginal(ctx, userID, shadowFileID, "insert activity photo rollback")
		if isActivityPhotoUniqueHashViolation(err) {
			existing, lookupErr := s.DB.GetActivityPhotoByHash(ctx, userID, fileHash)
			if lookupErr != nil {
				return nil, lookupErr
			}
			if existing != nil {
				return s.finalizeExactActivityPhotoDuplicate(ctx, existing, userID, req.target, req.file, opts)
			}
		}
		return nil, fmt.Errorf("insert activity photo: %w", err)
	}

	// Store thumb/preview via ShadowFS with parent_type='photo' (needs photo ID from insert).
	if s.ShadowFS != nil && saved.ID != "" {
		s.storeActivityPhotoDerivatives(ctx, userID, saved.ID, fileHash, thumbData, previewData)
	}

	opts.afterPhotoResolution(func() {
		var photoFileID string
		if saved.FileID != nil {
			photoFileID = *saved.FileID
		}
		s.publishPhotoEmbed(userID, saved.ID, photoFileID, media.contentType, enrichSettings)
	})

	result := &PhotoResult{
		PhotoID:    saved.ID,
		ActivityID: activityID,
		Status:     "created",
	}
	if media.pHashOK {
		result.PHash = media.pHash
	}
	return result, nil
}

func (s *Service) storeActivityPhotoDerivatives(ctx context.Context, userID, photoID, fileHash string, thumbData, previewData []byte) (string, string) {
	if s.ShadowFS == nil || photoID == "" {
		return "", ""
	}
	var thumbID, previewID string
	if thumbData != nil {
		rec, err := s.ShadowFS.Put(ctx, shadowfs.PhotoDerivative(userID, photoID, fileHash, "thumb", thumbData), bytes.NewReader(thumbData))
		if err != nil {
			slog.Warn("importer: ShadowFS.Put thumb failed", "photo_id", photoID, "reason", importdiag.LogReason(err))
		} else {
			thumbID = rec.ID
		}
	}
	if previewData != nil {
		rec, err := s.ShadowFS.Put(ctx, shadowfs.PhotoDerivative(userID, photoID, fileHash, "preview", previewData), bytes.NewReader(previewData))
		if err != nil {
			slog.Warn("importer: ShadowFS.Put preview failed", "photo_id", photoID, "reason", importdiag.LogReason(err))
		} else {
			previewID = rec.ID
		}
	}
	return thumbID, previewID
}

// ProcessOrphanPhoto handles a photo without a known activity.
// If an activity covers the time the photo was taken, the photo is imported
// for it (status: "matched", or "duplicate" if the user already has it).
// Otherwise the photo is stored in ShadowFS and a corresponding import_queue
// record (queue_type="image_no_match") is created (status: "queued"), unless
// the user already has the photo, is still to assign it or discarded it
// (status: "duplicate").
func (s *Service) ProcessOrphanPhoto(ctx context.Context, userID string, photoBytes []byte, meta PhotoMetadata) (*OrphanResult, error) {
	return s.ProcessOrphanPhotoWithOptions(ctx, userID, photoBytes, meta, PhotoProcessOptions{})
}

// ProcessOrphanPhotoWithOptions is ProcessOrphanPhoto for a photo that may have
// to be left out (status: "left_out").
func (s *Service) ProcessOrphanPhotoWithOptions(ctx context.Context, userID string, photoBytes []byte, meta PhotoMetadata, opts PhotoProcessOptions) (*OrphanResult, error) {
	file := readPhotoFile(photoBytes, meta)
	takenAt, err := PhotoSearchTime(ctx, s.DB, userID, file.own.TakenAt)
	if err != nil {
		return nil, fmt.Errorf("read time of orphan photo: %w", err)
	}
	if takenAt == nil {
		takenAt = meta.TakenAt
	}

	// 1. Time-based activity lookup
	if takenAt != nil {
		activityID, err := s.DB.FindActivityIDAtTime(ctx, userID, *takenAt)
		if err != nil {
			if opts.LeaveOut {
				return nil, fmt.Errorf("find activity of orphan photo: %w", err)
			}
			slog.Warn("importer: FindActivityIDAtTime failed", "reason", importdiag.LogReason(err))
		}
		if activityID != "" {
			opts.FoundByTime = true
			result, err := s.processPhotoFile(ctx, userID, activityID, file, opts)
			if err != nil {
				return nil, fmt.Errorf("process orphan photo (matched): %w", err)
			}
			switch result.Status {
			case "duplicate_exact", "duplicate_phash":
				return &OrphanResult{Status: "duplicate", ActivityID: activityID, QueueEntryID: result.PhotoID}, nil
			}
			return &OrphanResult{Status: "matched", ActivityID: activityID, QueueEntryID: result.PhotoID}, nil
		}
	}

	// 2. No match — store and enqueue for manual review. The lock keeps a
	// second import from queueing the photo between the check and the insert.
	ctx, finish, err := startPhotoProcessing(ctx, userID, s.lockUserPhotoDedup)
	if err != nil {
		return nil, err
	}
	defer finish()
	hashArr := sha256.Sum256(photoBytes)
	fileHash := hex.EncodeToString(hashArr[:])
	known, err := s.DB.PhotoNeedsNoQuestion(ctx, userID, int64(len(photoBytes)), fileHash)
	if err != nil {
		return nil, fmt.Errorf("look up orphan photo: %w", err)
	}
	if known {
		return &OrphanResult{Status: "duplicate"}, nil
	}
	if opts.LeaveOut {
		return &OrphanResult{Status: "left_out"}, nil
	}

	ct := file.source.ContentType

	// Generate thumbnail (200px) for the queue preview
	isVideo := strings.HasPrefix(ct, "video/")
	var thumbData []byte
	ext := fileExtFromContentType(ct, meta.OriginalFilename)
	switch {
	case isVideo:
		if td, err := imageutil.GenerateThumbnailFFmpeg(photoBytes, ext, 200, 0); err == nil {
			thumbData = td
		}
	case usesFFmpegStillPipeline(ct):
		if td, err := imageutil.GenerateThumbnailFFmpeg(photoBytes, ext, 200, 0); err == nil {
			thumbData = td
		}
	default:
		thumbData, _ = imageutil.Resize(photoBytes, 200, 200, 80)
	}

	fileSize := int64(len(photoBytes))
	queueMeta := photoQueueMetadata(file, takenAt)

	if s.ShadowFS != nil {
		// ShadowFS path: store original via ShadowFS (assigned to _temp internally).
		rec, putErr := s.ShadowFS.Put(ctx, shadowfs.FileEntry{
			UserID:      userID,
			FileType:    "media",
			ContentType: ct,
			FileName:    meta.OriginalFilename,
			SizeBytes:   fileSize,
			FileHash:    fileHash,
			Tags:        map[string]string{"queue_type": "image_no_match"},
		}, bytes.NewReader(photoBytes))
		if putErr != nil {
			return nil, fmt.Errorf("shadowfs put orphan photo: %w", putErr)
		}
		queueMeta["file_store_id"] = rec.ID
		queueMeta["storage_backend"] = rec.StorageBackend
		queueMeta["storage_path"] = rec.StoragePath

		// Store thumbnail via ShadowFS (best-effort).
		if thumbData != nil {
			thumbName := fileHash + "_thumb.jpg"
			thumbRec, thumbErr := s.ShadowFS.Put(ctx, shadowfs.FileEntry{
				UserID:      userID,
				FileType:    "thumb",
				ContentType: "image/jpeg",
				FileName:    thumbName,
				SizeBytes:   int64(len(thumbData)),
				FileHash:    fileHash + "_thumb",
				Tags:        map[string]string{"queue_type": "image_no_match_thumb"},
				// Another queued photo can have the same thumbnail.
				DistinctUpload: true,
			}, bytes.NewReader(thumbData))
			if thumbErr == nil {
				queueMeta["file_store_id_thumb"] = thumbRec.ID
				queueMeta["storage_backend_thumb"] = thumbRec.StorageBackend
				queueMeta["storage_path_thumb"] = thumbRec.StoragePath
			} else {
				slog.Warn("importer: orphan thumb ShadowFS.Put failed", "reason", importdiag.LogReason(thumbErr))
			}
		}
	} else {
		return nil, fmt.Errorf("no storage backend configured")
	}

	storageBackend, _ := queueMeta["storage_backend"].(string)
	storagePath, _ := queueMeta["storage_path"].(string)
	queueItem := database.ImportQueueItem{
		UserID:           userID,
		QueueType:        "image_no_match",
		OriginalFilename: meta.OriginalFilename,
		ContentType:      ct,
		FileSizeBytes:    &fileSize,
		StorageBackend:   &storageBackend,
		StoragePath:      &storagePath,
		Metadata:         queueMeta,
	}
	entryID, err := s.DB.CreateImportQueueItem(ctx, queueItem)
	if err != nil {
		if fileID, ok := queueMeta["file_store_id"].(string); ok && fileID != "" {
			s.deleteStoredPhotoOriginal(ctx, userID, fileID, "orphan queue rollback")
		}
		if fileID, ok := queueMeta["file_store_id_thumb"].(string); ok && fileID != "" {
			s.deleteStoredPhotoOriginal(ctx, userID, fileID, "orphan queue thumb rollback")
		}
		return nil, fmt.Errorf("create import queue item: %w", err)
	}

	return &OrphanResult{Status: "queued", QueueEntryID: entryID}, nil
}
