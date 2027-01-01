package importer

import (
	"testing"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/imageutil"
)

func TestNewPhotoRecordMetadata(t *testing.T) {
	takenAt, lat, lng := time.Unix(100, 0), 0.0, -0.5
	req := activityPhotoImport{
		userID: "user-a", target: &photoHolder{id: "activity-a"}, fileHash: "hash-a",
		file:  photoFile{data: []byte("sample"), source: PhotoMetadata{OriginalFilename: "sample.jpg"}},
		media: activityPhotoMedia{contentType: "image/jpeg", pHashOK: true, pHash: 0},
	}
	photo := newActivityPhotoRecord(req, photoDetails{takenAt: &takenAt, lat: &lat, lng: &lng, locationSource: "exif"}, "file-a", 32, 16)
	if photo.UserID != "user-a" || photo.ActivityID == nil || *photo.ActivityID != "activity-a" || photo.FileID == nil || *photo.FileID != "file-a" || photo.FileHash == nil || *photo.FileHash != "hash-a" || photo.FileSizeBytes != 6 || photo.S3Bucket != mediaBucket || photo.OriginalFilename != "sample.jpg" || photo.ContentType != "image/jpeg" {
		t.Fatalf("record identity = %#v", photo)
	}
	if photo.TakenAt != &takenAt || photo.Lat != &lat || photo.Lng != &lng || photo.LocationSource == nil || *photo.LocationSource != "exif" || photo.PHash == nil || *photo.PHash != 0 || photo.Width == nil || *photo.Width != 32 || photo.Height == nil || *photo.Height != 16 || photo.IsVideo {
		t.Fatalf("record metadata = %#v", photo)
	}
	if photo.DurationS != nil || photo.VideoWidth != nil || photo.VideoHeight != nil {
		t.Fatalf("unexpected video metadata = %#v", photo)
	}
}

func TestNewPhotoRecordOptionalFields(t *testing.T) {
	photo := newActivityPhotoRecord(activityPhotoImport{}, photoDetails{}, "", 0, 10)
	if photo.ActivityID != nil || photo.FileID != nil || photo.PHash != nil || photo.Width != nil || photo.Height != nil || photo.Lat != nil || photo.Lng != nil || photo.LocationSource != nil {
		t.Fatalf("optional fields = %#v", photo)
	}
	if photo.FileHash == nil || *photo.FileHash != "" {
		t.Fatal("file hash pointer must remain present")
	}
}

func TestNewPhotoRecordVideoMetadataPrecedence(t *testing.T) {
	duration, width, height := 1.0, 32, 16
	req := activityPhotoImport{
		file:  photoFile{source: PhotoMetadata{DurationS: &duration, VideoWidth: &width, VideoHeight: &height}},
		media: activityPhotoMedia{isVideo: true},
	}
	photo := newActivityPhotoRecord(req, photoDetails{}, "", 32, 16)
	if !photo.IsVideo || photo.DurationS != &duration || photo.VideoWidth != &width || photo.VideoHeight != &height {
		t.Fatalf("caller fallback = %#v", photo)
	}
	req.media.videoMeta = &imageutil.VideoMeta{DurationS: 2, Width: 64, Height: 32}
	photo = newActivityPhotoRecord(req, photoDetails{}, "", 64, 32)
	if photo.DurationS == nil || *photo.DurationS != 2 || photo.VideoWidth == nil || *photo.VideoWidth != 64 || photo.VideoHeight == nil || *photo.VideoHeight != 32 {
		t.Fatalf("probed metadata = %#v", photo)
	}
	req.media.videoMeta = nil
	req.file.source.DurationS = nil
	photo = newActivityPhotoRecord(req, photoDetails{}, "", 32, 16)
	if photo.DurationS != nil || photo.VideoWidth != nil || photo.VideoHeight != nil {
		t.Fatalf("duration-less fallback = %#v", photo)
	}
}
