package importer

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/importdiag"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func newActivityPhotoRecord(req activityPhotoImport, shadowFileID string, imgWidth, imgHeight int) model.ActivityPhoto {
	userID, activityID, photoBytes, meta := req.userID, req.activityID, req.photoBytes, req.meta
	fileHash, media := req.fileHash, req.media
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

	return photo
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
		slog.Error("importer: enrich photo metadata failed", "photo", photoID, "reason", importdiag.LogReason(err))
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
