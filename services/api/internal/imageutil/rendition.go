package imageutil

import (
	"context"
	"strings"
)

// Rendition describes a smaller JPEG copy of a photo or video: both edges fit
// within MaxEdge pixels. The zero value stands for no copy, so the original is
// shown.
type Rendition struct {
	MaxEdge int
	Quality int // JPEG quality, 1-100. ffmpeg uses its own.
}

// Thumbnail is the small copy for lists, grids and map markers.
var Thumbnail = Rendition{MaxEdge: 200, Quality: 80}

// Card is the copy for photo tiles and cards, sharp on displays with a high
// pixel density too.
var Card = Rendition{MaxEdge: 800, Quality: 85}

// Values of the preview size setting. Each one names the longest edge.
const (
	PreviewSize1080p    = "1080p" // 1920 px
	PreviewSizeWQHD     = "wqhd"  // 2560 px, the default
	PreviewSize4K       = "4k"    // 3840 px
	PreviewSizeOriginal = "original"
)

// IsPreviewSize reports whether setting is one of the preview sizes.
func IsPreviewSize(setting string) bool {
	switch setting {
	case PreviewSize1080p, PreviewSizeWQHD, PreviewSize4K, PreviewSizeOriginal:
		return true
	}
	return false
}

// Preview returns the large copy of media of contentType under a preview size
// setting. An unknown or empty setting counts as the default. "original" makes
// no copy of an image that browsers can show. Other images still need one, and
// videos get a frame of the default size whatever the setting says.
func Preview(setting, contentType string) Rendition {
	edge := 2560
	if !isVideo(contentType) {
		switch setting {
		case PreviewSize1080p:
			edge = 1920
		case PreviewSize4K:
			edge = 3840
		case PreviewSizeOriginal:
			if shownByBrowsers(contentType) {
				return Rendition{}
			}
			edge = 3840
		}
	}
	return Rendition{MaxEdge: edge, Quality: 85}
}

// Source is the photo or video a rendition is made from.
type Source struct {
	Data        []byte
	ContentType string
	Ext         string  // file extension with the dot, tells ffmpeg the format
	FrameS      float64 // position of the frame taken from a video, in seconds
}

// Render makes the rendition r of src, upright and never larger than src. It
// returns nil without an error if none is needed because browsers can show the
// original and it is small enough, or because r is the zero value.
func Render(ctx context.Context, src Source, r Rendition) ([]byte, error) {
	if r.MaxEdge <= 0 {
		return nil, nil
	}
	if isVideo(src.ContentType) {
		return GenerateThumbnailFFmpegContext(ctx, src.Data, src.Ext, r.MaxEdge, src.FrameS)
	}
	if needsFFmpeg(src.ContentType) {
		return stillImageFFmpeg(ctx, src.Data, src.Ext, r.MaxEdge)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return resize(src.Data, r.MaxEdge, r.MaxEdge, r.Quality, !shownByBrowsers(src.ContentType))
}

func isVideo(contentType string) bool { return strings.HasPrefix(contentType, "video/") }

// needsFFmpeg reports whether the image decoders of this program cannot read
// images of contentType.
func needsFFmpeg(contentType string) bool {
	switch contentType {
	case "image/heic", "image/heif", "image/jxl", "image/avif":
		return true
	}
	return false
}

// shownByBrowsers reports whether every supported browser shows images of
// contentType.
func shownByBrowsers(contentType string) bool {
	switch contentType {
	case "image/jpeg", "image/jpg", "image/png", "image/gif", "image/webp", "image/bmp":
		return true
	}
	return false
}
