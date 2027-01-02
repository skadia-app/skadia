package importer

import (
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func newActivityPhotoRecord(req activityPhotoImport, details photoDetails, shadowFileID string, imgWidth, imgHeight int) model.ActivityPhoto {
	userID, activityID, photoBytes, meta := req.userID, req.activityID(), req.file.data, req.file.source
	fileHash, media := req.file.hash, req.media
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
		TakenAt:          details.takenAt,
		IsVideo:          media.isVideo,
	}
	if shadowFileID != "" {
		photo.FileID = &shadowFileID
	}

	if details.lat != nil {
		photo.Lat, photo.Lng = details.lat, details.lng
		if details.locationSource != "" {
			photo.LocationSource = &details.locationSource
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
