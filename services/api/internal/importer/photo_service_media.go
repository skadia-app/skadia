package importer

import (
	"bytes"
	"context"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"log/slog"
	"net/http"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/imageutil"
	"github.com/skadia-app/skadia/services/api/internal/importdiag"
	"github.com/skadia-app/skadia/services/api/internal/model"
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
	// 2. Determine content type: trust meta.ContentType if provided; otherwise sniff bytes.
	ct := meta.ContentType
	if ct == "" {
		sniff := photoBytes
		if len(sniff) > 512 {
			sniff = sniff[:512]
		}
		ct = http.DetectContentType(sniff)
		// Fallback for HEIC/JXL/AVIF/video that returns application/octet-stream.
		if ct == "application/octet-stream" || ct == "application/zip" {
			ct = contentTypeFromFilename(meta.OriginalFilename)
		}
	}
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

func buildNewActivityPhotoDerivatives(ctx context.Context, photoBytes []byte, meta PhotoMetadata, media activityPhotoMedia, enrichSettings *model.EnrichmentSettings) ([]byte, []byte) {
	ct, ext, isVideo, videoMeta := media.contentType, media.ext, media.isVideo, media.videoMeta
	// Thumbnail (200px) — first frame for video or ffmpeg-only images, otherwise imageutil.Resize
	var thumbData []byte
	switch {
	case isVideo:
		if td, err := imageutil.GenerateThumbnailFFmpegContext(ctx, photoBytes, ext, 200, 0); err == nil {
			thumbData = td
		} else {
			slog.Warn("importer: ffmpeg video thumbnail failed", "reason", importdiag.LogReason(err))
		}
	case usesFFmpegStillPipeline(ct):
		if td, err := imageutil.GenerateThumbnailFFmpegContext(ctx, photoBytes, ext, 200, 0); err == nil {
			thumbData = td
		} else {
			slog.Warn("importer: ffmpeg image thumbnail failed", "reason", importdiag.LogReason(err))
		}
	default:
		thumbData, _ = imageutil.Resize(photoBytes, 200, 200, 80)
	}

	// Preview thumbnail (2048px for images; mid-frame for video)
	var previewData []byte
	if isVideo {
		var midOffset float64
		if videoMeta != nil && videoMeta.DurationS > 2 {
			midOffset = videoMeta.DurationS / 2
		}
		if pd, err := imageutil.GenerateThumbnailFFmpegContext(ctx, photoBytes, ext, 2560, midOffset); err == nil {
			previewData = pd
		} else {
			slog.Warn("importer: ffmpeg video preview failed", "reason", importdiag.LogReason(err))
		}
	} else {
		// Load user preview size setting; default to 2048px on error.
		maxW, maxH := 2048, 2048
		if enrichSettings != nil {
			if w, h := imageutil.PreviewSizePixels(enrichSettings.PhotoPreviewSize); w > 0 {
				maxW, maxH = w, h
			}
		}
		if usesFFmpegStillPipeline(ct) {
			previewData, _ = imageutil.GenerateThumbnailFFmpegContext(ctx, photoBytes, ext, maxW, 0)
		} else {
			previewData, _ = imageutil.Resize(photoBytes, maxW, maxH, 85)
		}
	}

	return thumbData, previewData
}

func usesFFmpegStillPipeline(ct string) bool {
	switch ct {
	case "image/heic", "image/heif", "image/jxl", "image/avif":
		return true
	default:
		return false
	}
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

func buildActivityPhotoDerivatives(ctx context.Context, photoBytes []byte, ct, ext string, videoMeta *imageutil.VideoMeta, settings *model.EnrichmentSettings) ([]byte, []byte) {
	isVideo := strings.HasPrefix(ct, "video/")
	var thumbData []byte
	switch {
	case isVideo:
		if td, err := imageutil.GenerateThumbnailFFmpegContext(ctx, photoBytes, ext, 200, 0); err == nil {
			thumbData = td
		}
	case usesFFmpegStillPipeline(ct):
		if td, err := imageutil.GenerateThumbnailFFmpegContext(ctx, photoBytes, ext, 200, 0); err == nil {
			thumbData = td
		}
	default:
		thumbData, _ = imageutil.Resize(photoBytes, 200, 200, 80)
	}

	var previewData []byte
	if isVideo {
		var midOffset float64
		if videoMeta != nil && videoMeta.DurationS > 2 {
			midOffset = videoMeta.DurationS / 2
		}
		previewData, _ = imageutil.GenerateThumbnailFFmpegContext(ctx, photoBytes, ext, 2560, midOffset)
	} else {
		maxW, maxH := 2048, 2048
		if settings != nil {
			if w, h := imageutil.PreviewSizePixels(settings.PhotoPreviewSize); w > 0 {
				maxW, maxH = w, h
			}
		}
		if usesFFmpegStillPipeline(ct) {
			previewData, _ = imageutil.GenerateThumbnailFFmpegContext(ctx, photoBytes, ext, maxW, 0)
		} else {
			previewData, _ = imageutil.Resize(photoBytes, maxW, maxH, 85)
		}
	}
	return thumbData, previewData
}

// contentTypeFromFilename derives a MIME type from a filename's extension.
// Used as fallback when http.DetectContentType returns application/octet-stream.
func contentTypeFromFilename(filename string) string {
	dot := strings.LastIndex(filename, ".")
	if dot < 0 {
		return "application/octet-stream"
	}
	switch strings.ToLower(filename[dot:]) {
	case ".heic", ".heif":
		return "image/heic"
	case ".jxl":
		return "image/jxl"
	case ".avif":
		return "image/avif"
	case ".mp4", ".m4v":
		return "video/mp4"
	case ".mov":
		return "video/quicktime"
	case ".avi":
		return "video/x-msvideo"
	case ".mkv":
		return "video/x-matroska"
	case ".webm":
		return "video/webm"
	default:
		return "application/octet-stream"
	}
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
