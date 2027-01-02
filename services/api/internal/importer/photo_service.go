package importer

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/importdiag"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/phototour"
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
	result, err := s.processPhotoWithOptionsLocked(ctx, userID, activityID, file, opts)
	if err == nil && result.Status == "duplicate_phash" {
		// The photo only looks like another one, so a question about it stays.
		_, err = s.refreshPhotoQuestion(ctx, userID, file, nil, nil)
	}
	if err != nil {
		return nil, err
	}
	return result, nil
}

// processPhotoWithOptionsLocked requires the user's photo dedup lock. Queue
// resolution keeps that lock until its mutation is either accepted or undone.
func (s *Service) processPhotoWithOptionsLocked(ctx context.Context, userID, activityID string, file photoFile, opts PhotoProcessOptions) (*PhotoResult, error) {
	waiting, err := s.DB.WaitingPhotoQuestions(ctx, userID, file.size(), file.hash)
	if err != nil {
		return nil, err
	}
	opts.replacedFileIDs = append(opts.replacedFileIDs, questionFileIDs(waiting)...)
	result, err := s.processHashedPhoto(ctx, userID, activityID, file, opts)
	if err != nil {
		return nil, err
	}
	if result.Status != "duplicate_phash" && result.ActivityID != "" {
		// The photo is on an activity now, so no question about it is open and an
		// earlier discard no longer counts. A discard during a queue assignment
		// undoes the assignment and stays.
		opts.afterPhotoResolution(func() { s.closePhotoQuestions(ctx, userID, file, result.ActivityID, false) })
	}
	return result, nil
}

func (s *Service) processHashedPhoto(ctx context.Context, userID, activityID string, file photoFile, opts PhotoProcessOptions) (*PhotoResult, error) {
	target, err := s.photoHolder(ctx, userID, activityID, opts.takenAt)
	if err != nil {
		return nil, err
	}

	// Load enrichment settings once — used for pHash threshold, preview size, and clip frames.
	enrichSettings, err := s.DB.GetEnrichmentSettings(ctx, userID)
	if err != nil {
		slog.Warn("ProcessPhoto: get enrichment settings failed", "reason", importdiag.LogReason(err))
	}

	// 1. SHA256 exact dedup
	if existing, err := s.DB.GetActivityPhotoByHash(ctx, userID, file.hash); err == nil && existing != nil {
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
		media: media, settings: enrichSettings,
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
	fileHash, media, enrichSettings := req.file.hash, req.media, req.settings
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

	copies := renderPhotoCopies(ctx, photoBytes, media.contentType, media.ext, media.videoMeta, enrichSettings)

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

	shadowFileID, storeErr := s.storeActivityPhotoOriginal(ctx, userID, activityID, photoBytes, meta, media.contentType, fileHash, opts.replacedFileIDs...)
	if storeErr != nil {
		slog.Warn("importer: ShadowFS.Put photo failed", "reason", importdiag.LogReason(storeErr))
		return nil, fmt.Errorf("store activity photo original: %w", storeErr)
	}

	// Thumb/preview are stored via ShadowFS after DB insert (see below)
	// so we can use parent_type='photo' with the photo ID. Legacy S3 paths
	// are still computed for the DB model but no longer uploaded.
	if copies.thumb == nil {
		s3KeyThumb = s3Key
	}
	if copies.preview != nil {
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
		s.storeActivityPhotoDerivatives(ctx, userID, saved.ID, fileHash, copies.thumb, copies.preview)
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

// ProcessOrphanPhoto handles a photo without a known activity. The status of
// the result says what became of it:
//   - "duplicate": the user has the photo on an activity already, or one that
//     looks the same. An import also says so if the photo waits for an answer
//     or was discarded.
//   - "matched": it was imported for the tour that it was found to belong to.
//   - "queued": the user is asked for the activity in the import queue.
//   - "left_out": see PhotoProcessOptions.LeaveOut.
func (s *Service) ProcessOrphanPhoto(ctx context.Context, userID string, photoBytes []byte, meta PhotoMetadata) (*OrphanResult, error) {
	return s.ProcessOrphanPhotoWithOptions(ctx, userID, photoBytes, meta, PhotoProcessOptions{})
}

func (s *Service) ProcessOrphanPhotoWithOptions(ctx context.Context, userID string, photoBytes []byte, meta PhotoMetadata, opts PhotoProcessOptions) (*OrphanResult, error) {
	file := readPhotoFile(photoBytes, meta)
	ctx, finish, err := startPhotoProcessing(ctx, userID, s.lockUserPhotoDedup)
	if err != nil {
		return nil, err
	}
	defer finish()

	existing, err := s.DB.GetActivityPhotoByHash(ctx, userID, file.hash)
	if err != nil {
		return nil, fmt.Errorf("look up orphan photo: %w", err)
	}
	if existing != nil && existing.ActivityID != "" {
		return s.importFoundPhoto(ctx, userID, phototour.Activity{ID: existing.ActivityID}, file, opts)
	}
	search, err := s.searchPhotoTour(ctx, userID, file)
	if err != nil {
		return nil, err
	}
	if search.found == nil {
		return s.askAboutPhoto(ctx, userID, file, search, opts)
	}
	opts.takenAt = &search.found.At
	result, err := s.importFoundPhoto(ctx, userID, search.found.ActivityAt(search.found.At), file, opts)
	if err == nil && result.similar {
		_, err = s.refreshPhotoQuestion(ctx, userID, file, &search, nil)
	}
	if err != nil {
		return nil, err
	}
	return result, nil
}

// importFoundPhoto imports a photo for the activity it was found to belong to.
func (s *Service) importFoundPhoto(ctx context.Context, userID string, activity phototour.Activity, file photoFile, opts PhotoProcessOptions) (*OrphanResult, error) {
	photo, err := s.processPhotoWithOptionsLocked(ctx, userID, activity.ID, file, opts)
	if err != nil {
		return nil, fmt.Errorf("process orphan photo (matched): %w", err)
	}
	result := &OrphanResult{
		Status: "matched", ActivityID: photo.ActivityID,
		Replaced: photo.Status == "replaced", similar: photo.Status == "duplicate_phash",
	}
	if activity.Title != "" {
		result.ActivityTitle = &activity.Title
	}
	if result.similar || photo.Status == "duplicate_exact" {
		result.Status = "duplicate"
	}
	return result, nil
}
