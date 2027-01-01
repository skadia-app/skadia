package importer

import (
	"bytes"
	"context"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"log/slog"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/imageutil"
	"github.com/skadia-app/skadia/services/api/internal/importdiag"
	"github.com/skadia-app/skadia/services/api/internal/phash"
	_ "golang.org/x/image/tiff"
	_ "golang.org/x/image/webp"
)

type activityPhotoMedia struct {
	contentType string
	ext         string
	isVideo     bool
	videoMeta   *imageutil.VideoMeta
	pHash       int64
	pHashOK     bool
}

func inspectActivityPhoto(ctx context.Context, photoBytes []byte, meta PhotoMetadata) activityPhotoMedia {
	ct := meta.ContentType
	ext := fileExtFromContentType(ct, meta.OriginalFilename)

	isVideo := strings.HasPrefix(ct, "video/")

	var videoMeta *imageutil.VideoMeta
	if isVideo {
		if vm, err := imageutil.ProbeMediaContext(ctx, photoBytes, ext); err == nil {
			videoMeta = &vm
		} else {
			slog.Warn("importer: ffprobe failed", "reason", importdiag.LogReason(err))
		}
	}

	// 3. Compute pHash
	var pHashVal int64
	var pHashOk bool
	if isVideo {
		durationS := 30.0
		if videoMeta != nil && videoMeta.DurationS > 0 {
			durationS = videoMeta.DurationS
		} else if meta.DurationS != nil {
			durationS = *meta.DurationS
		}
		if h, err := phash.ComputeVideoHashContext(ctx, photoBytes, durationS); err == nil {
			pHashVal = int64(h)
			pHashOk = true
		} else {
			slog.Warn("importer: video phash failed", "reason", importdiag.LogReason(err))
		}
	} else {
		if h, err := phash.ComputeFromBytes(photoBytes); err == nil {
			pHashVal = int64(h)
			pHashOk = true
		} else {
			if h2, err2 := phash.ComputeViaFFmpegWithExtContext(ctx, photoBytes, ext); err2 == nil {
				pHashVal = int64(h2)
				pHashOk = true
			} else {
				slog.Warn("importer: phash computation failed, importing with phash=NULL", "reason", importdiag.LogReason(err))
			}
		}
	}

	return activityPhotoMedia{contentType: ct, ext: ext, isVideo: isVideo, videoMeta: videoMeta, pHash: pHashVal, pHashOK: pHashOk}
}

func decodePhotoDimensions(ctx context.Context, data []byte, ext string) (int, int) {
	if img, _, err := image.Decode(bytes.NewReader(data)); err == nil {
		return img.Bounds().Dx(), img.Bounds().Dy()
	}
	if meta, err := imageutil.ProbeMediaContext(ctx, data, ext); err == nil && meta.Width > 0 && meta.Height > 0 {
		return meta.Width, meta.Height
	}
	return 0, 0
}

// fileExtFromContentType returns the canonical file extension (with dot) for a content type.
// Prefers the extension from the original filename when available.
func fileExtFromContentType(ct, originalFilename string) string {
	if dot := strings.LastIndex(originalFilename, "."); dot >= 0 {
		origExt := strings.ToLower(originalFilename[dot:])
		switch origExt {
		case ".jpg", ".jpeg", ".png", ".gif", ".webp", ".tiff", ".tif",
			".heic", ".heif", ".avif", ".jxl",
			".mp4", ".m4v", ".mov", ".avi", ".mkv", ".webm":
			return origExt
		}
	}
	switch {
	case strings.Contains(ct, "png"):
		return ".png"
	case strings.Contains(ct, "gif"):
		return ".gif"
	case strings.Contains(ct, "webp"):
		return ".webp"
	case strings.Contains(ct, "heic") || strings.Contains(ct, "heif"):
		return ".heic"
	case strings.Contains(ct, "avif"):
		return ".avif"
	case strings.Contains(ct, "jxl"):
		return ".jxl"
	case strings.Contains(ct, "video/mp4"):
		return ".mp4"
	case strings.Contains(ct, "quicktime"):
		return ".mov"
	case strings.Contains(ct, "x-msvideo"):
		return ".avi"
	case strings.Contains(ct, "x-matroska"):
		return ".mkv"
	case strings.Contains(ct, "webm"):
		return ".webm"
	default:
		return ".jpg"
	}
}
