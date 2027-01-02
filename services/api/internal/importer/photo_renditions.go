package importer

import (
	"context"
	"log/slog"

	"github.com/skadia-app/skadia/services/api/internal/imageutil"
	"github.com/skadia-app/skadia/services/api/internal/importdiag"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// PhotoRendition names a smaller copy of a photo by its file type in the store.
type PhotoRendition string

const (
	PhotoThumb   PhotoRendition = "thumb"
	PhotoPreview PhotoRendition = "preview"
)

// renderPhoto makes a smaller copy of a photo or video. Every way a photo takes
// into the library, and every later renewal, comes through here. It returns nil
// without an error if the original serves as this copy. settings may be nil.
func renderPhoto(ctx context.Context, kind PhotoRendition, data []byte, contentType, ext string, durationS float64, settings *model.EnrichmentSettings) ([]byte, error) {
	src := imageutil.Source{Data: data, ContentType: contentType, Ext: ext}
	target := imageutil.Thumbnail
	if kind == PhotoPreview {
		size := ""
		if settings != nil {
			size = settings.PhotoPreviewSize
		}
		target = imageutil.Preview(size, contentType)
		if durationS > 2 {
			// The middle says more about a video than its first frame.
			src.FrameS = durationS / 2
		}
	}
	return imageutil.Render(ctx, src, target)
}

// photoRenditions are the smaller copies of a photo before they are stored.
type photoRenditions struct {
	thumb, preview     []byte // nil: none needed, or making it failed
	noThumb, noPreview bool   // the original serves as this copy
}

func renderPhotoCopies(ctx context.Context, data []byte, contentType, ext string, videoMeta *imageutil.VideoMeta, settings *model.EnrichmentSettings) photoRenditions {
	durationS := 0.0
	if videoMeta != nil {
		durationS = videoMeta.DurationS
	}
	render := func(kind PhotoRendition) (out []byte, notNeeded bool) {
		out, err := renderPhoto(ctx, kind, data, contentType, ext, durationS, settings)
		if err != nil {
			slog.Warn("importer: photo rendition failed", "kind", kind, "reason", importdiag.LogReason(err))
		}
		return out, out == nil && err == nil
	}
	var copies photoRenditions
	copies.thumb, copies.noThumb = render(PhotoThumb)
	copies.preview, copies.noPreview = render(PhotoPreview)
	return copies
}
