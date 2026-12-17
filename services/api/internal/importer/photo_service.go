package importer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/event"
	"github.com/skadia-app/skadia/services/api/internal/imageutil"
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
	// Load enrichment settings once — used for pHash threshold, preview size, and clip frames.
	enrichSettings, err := s.DB.GetEnrichmentSettings(ctx, userID)
	if err != nil {
		slog.Warn("ProcessPhoto: get enrichment settings failed", "error", err)
	}

	// 1. SHA256 exact dedup
	hashArr := sha256.Sum256(photoBytes)
	fileHash := hex.EncodeToString(hashArr[:])

	locSrc := sanitizePhotoLocationSource(meta.LocationSource)
	if existing, err := s.DB.GetActivityPhotoByHash(ctx, userID, fileHash); err == nil && existing != nil {
		if existing.ActivityID != "" || activityID == "" {
			return s.finalizeExactActivityPhotoDuplicate(ctx, existing, userID, activityID, meta, locSrc, opts)
		}
	} else if err != nil {
		return nil, fmt.Errorf("lookup exact activity photo duplicate: %w", err)
	}

	media := inspectActivityPhoto(photoBytes, meta)
	req := activityPhotoImport{
		userID: userID, activityID: activityID, photoBytes: photoBytes,
		meta: meta, opts: opts, fileHash: fileHash, locationSource: locSrc,
		media: media, settings: enrichSettings,
	}

	unlockDedup, err := s.lockUserPhotoDedup(ctx, userID)
	if err != nil {
		return nil, err
	}
	defer unlockDedup()

	if existing, err := s.DB.GetActivityPhotoByHash(ctx, userID, fileHash); err == nil && existing != nil {
		return s.finalizeExactActivityPhotoDuplicate(ctx, existing, userID, activityID, meta, locSrc, opts)
	} else if err != nil {
		return nil, fmt.Errorf("recheck exact activity photo duplicate: %w", err)
	}

	if result, err := s.findActivityPhotoNearDuplicate(ctx, req); result != nil || err != nil {
		return result, err
	}
	return s.createActivityPhoto(ctx, req)
}

type activityPhotoImport struct {
	userID         string
	activityID     string
	photoBytes     []byte
	meta           PhotoMetadata
	opts           PhotoProcessOptions
	fileHash       string
	locationSource string
	media          activityPhotoMedia
	settings       *model.EnrichmentSettings
}

func (s *Service) createActivityPhoto(ctx context.Context, req activityPhotoImport) (*PhotoResult, error) {
	userID, activityID, photoBytes, meta, opts := req.userID, req.activityID, req.photoBytes, req.meta, req.opts
	fileHash, locSrc, media, enrichSettings := req.fileHash, req.locationSource, req.media, req.settings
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

	thumbData, previewData := buildNewActivityPhotoDerivatives(photoBytes, meta, media, enrichSettings)

	// Decode image dimensions for width/height columns
	var imgWidth, imgHeight int
	if !media.isVideo {
		imgWidth, imgHeight = decodePhotoDimensions(photoBytes, media.ext)
	} else if media.videoMeta != nil {
		imgWidth = media.videoMeta.Width
		imgHeight = media.videoMeta.Height
	}

	// S3 paths
	s3KeyPreview := ""
	s3Key := fmt.Sprintf("activity-photos/%s/%s%s", userID, fileHash, media.ext)
	s3KeyThumb := fmt.Sprintf("activity-photos/%s/%s_thumb.jpg", userID, fileHash)

	shadowFileID, storeErr := s.storeActivityPhotoOriginal(ctx, userID, activityID, photoBytes, meta, media.contentType, fileHash, opts.NetStorageFileID)
	if storeErr != nil {
		slog.Warn("importer: ShadowFS.Put photo failed", "err", storeErr)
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

	// Build DB model
	var actIDPtr *string
	if activityID != "" {
		actIDPtr = &activityID
	}
	hashCopy := fileHash
	photo := model.ActivityPhoto{
		UserID:           userID,
		ActivityID:       actIDPtr,
		S3Bucket:         mediaBucket,
		S3Key:            s3Key,
		S3KeyThumb:       s3KeyThumb,
		S3KeyPreview:     s3KeyPreview,
		OriginalFilename: meta.OriginalFilename,
		ContentType:      media.contentType,
		FileSizeBytes:    int64(len(photoBytes)),
		FileHash:         &hashCopy,
		TakenAt:          meta.TakenAt,
		IsVideo:          media.isVideo,
	}
	if shadowFileID != "" {
		photo.FileID = &shadowFileID
	}

	// Location fields from metadata
	if meta.Lat != nil {
		photo.Lat = meta.Lat
		photo.Lng = meta.Lng
		if meta.LocationSource != "" {
			ls := meta.LocationSource
			photo.LocationSource = &ls
		}
	}

	// pHash
	if media.pHashOK {
		photo.PHash = &media.pHash
	}

	// Image dimensions
	if imgWidth > 0 {
		photo.Width = &imgWidth
		photo.Height = &imgHeight
	}

	// Video metadata
	if media.videoMeta != nil {
		photo.DurationS = &media.videoMeta.DurationS
		photo.VideoWidth = &media.videoMeta.Width
		photo.VideoHeight = &media.videoMeta.Height
	} else if meta.DurationS != nil {
		// Use caller-supplied video metadata as fallback
		photo.DurationS = meta.DurationS
		photo.VideoWidth = meta.VideoWidth
		photo.VideoHeight = meta.VideoHeight
	}

	saved, err := s.DB.InsertActivityPhoto(ctx, photo)
	if err != nil {
		s.deleteStoredPhotoOriginal(ctx, userID, shadowFileID, "insert activity photo rollback")
		if isActivityPhotoUniqueHashViolation(err) {
			existing, lookupErr := s.DB.GetActivityPhotoByHash(ctx, userID, fileHash)
			if lookupErr != nil {
				return nil, lookupErr
			}
			if existing != nil {
				return s.finalizeExactActivityPhotoDuplicate(ctx, existing, userID, activityID, meta, locSrc, opts)
			}
		}
		return nil, fmt.Errorf("insert activity photo: %w", err)
	}

	// Store thumb/preview via ShadowFS with parent_type='photo' (needs photo ID from insert).
	if s.ShadowFS != nil && saved.ID != "" {
		s.storeActivityPhotoDerivatives(ctx, userID, saved.ID, fileHash, thumbData, previewData)
	}

	// Publish CLIP embed event (best-effort)
	if s.PhotoEmbedPublisher != nil {
		clipFrames := 4
		if enrichSettings != nil && enrichSettings.VideoClipFrames > 0 {
			clipFrames = enrichSettings.VideoClipFrames
		}
		var photoFileID string
		if saved.FileID != nil {
			photoFileID = *saved.FileID
		}
		ev := event.PhotoEmbedEvent{
			PhotoID:         saved.ID,
			UserID:          userID,
			FileID:          photoFileID,
			ContentType:     media.contentType,
			VideoClipFrames: clipFrames,
		}
		if err := s.PhotoEmbedPublisher.PublishPhotoEmbed(ev); err != nil {
			slog.Warn("importer: failed to publish photo embed event", "photo_id", saved.ID, "err", err)
		}
	}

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
	parentType := "photo"
	parentID := photoID
	var thumbID, previewID string
	if thumbData != nil {
		rec, err := s.ShadowFS.Put(ctx, shadowfs.FileEntry{
			UserID:      userID,
			FileType:    "thumb",
			ContentType: "image/jpeg",
			FileName:    fileHash + "_thumb.jpg",
			SizeBytes:   int64(len(thumbData)),
			FileHash:    fileHash + "_thumb",
			ParentType:  &parentType,
			ParentID:    &parentID,
		}, bytes.NewReader(thumbData))
		if err != nil {
			slog.Warn("importer: ShadowFS.Put thumb failed", "photo_id", photoID, "err", err)
		} else {
			thumbID = rec.ID
		}
	}
	if previewData != nil {
		rec, err := s.ShadowFS.Put(ctx, shadowfs.FileEntry{
			UserID:      userID,
			FileType:    "preview",
			ContentType: "image/jpeg",
			FileName:    fileHash + "_preview.jpg",
			SizeBytes:   int64(len(previewData)),
			FileHash:    fileHash + "_preview",
			ParentType:  &parentType,
			ParentID:    &parentID,
		}, bytes.NewReader(previewData))
		if err != nil {
			slog.Warn("importer: ShadowFS.Put preview failed", "photo_id", photoID, "err", err)
		} else {
			previewID = rec.ID
		}
	}
	return thumbID, previewID
}

// ProcessOrphanPhoto handles a photo without a known activity.
// If the photo's TakenAt timestamp falls within a known activity's window, it is
// immediately processed via ProcessPhoto (status: "matched").
// Otherwise the photo is stored in ShadowFS and a corresponding import_queue
// record (queue_type="image_no_match") is created (status: "queued").
func (s *Service) ProcessOrphanPhoto(ctx context.Context, userID string, photoBytes []byte, meta PhotoMetadata) (*OrphanResult, error) {
	// 1. Time-based activity lookup
	if meta.TakenAt != nil {
		activityID, err := s.DB.FindActivityIDAtTime(ctx, userID, *meta.TakenAt)
		if err != nil {
			slog.Warn("importer: FindActivityIDAtTime failed", "err", err)
		}
		if activityID != "" {
			result, err := s.ProcessPhoto(ctx, userID, activityID, photoBytes, meta)
			if err != nil {
				return nil, fmt.Errorf("process orphan photo (matched): %w", err)
			}
			return &OrphanResult{Status: "matched", ActivityID: activityID, QueueEntryID: result.PhotoID}, nil
		}
	}

	// 2. No match — store and enqueue for manual review
	hashArr := sha256.Sum256(photoBytes)
	fileHash := hex.EncodeToString(hashArr[:])

	// Determine content type
	ct := meta.ContentType
	if ct == "" {
		sniff := photoBytes
		if len(sniff) > 512 {
			sniff = sniff[:512]
		}
		ct = http.DetectContentType(sniff)
		if ct == "application/octet-stream" || ct == "application/zip" {
			ct = contentTypeFromFilename(meta.OriginalFilename)
		}
	}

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
	queueMeta := photoMetadataQueueMap(meta)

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
			}, bytes.NewReader(thumbData))
			if thumbErr == nil {
				queueMeta["file_store_id_thumb"] = thumbRec.ID
				queueMeta["storage_backend_thumb"] = thumbRec.StorageBackend
				queueMeta["storage_path_thumb"] = thumbRec.StoragePath
			} else {
				slog.Warn("importer: orphan thumb ShadowFS.Put failed", "err", thumbErr)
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
