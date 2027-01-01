package komoot

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/photofile"
)

// PhotosImporter imports photos from tour cover_images (own photos uploaded directly to a tour).
// Must run AFTER ActivitiesImporter to have TourActivityMap populated.
// Note: Komoot does NOT use type "photo" in the timeline — own photos come via cover_images.
type PhotosImporter struct {
	Client          *Client
	TourActivityMap map[int64]string // komoot_tour_id → skadia activity.ID (from ActivitiesImporter)
}

func (i *PhotosImporter) Name() string        { return "photos" }
func (i *PhotosImporter) Description() string { return "Tour-Fotos" }
func (i *PhotosImporter) Priority() int       { return 40 }

// Import downloads and stores own photos from each tour's cover_images (directly uploaded tour photos).
func (i *PhotosImporter) Import(ctx context.Context, p KomootImportParams) (*KomootImportResult, error) {
	result := &KomootImportResult{}

	if len(i.TourActivityMap) == 0 {
		slog.Info("komoot photos: no tours in map, skipping")
		return result, nil
	}

	total := len(i.TourActivityMap)
	idx := 0

	var batchIDPtr *string
	if p.BatchID != "" {
		batchIDPtr = &p.BatchID
	}

	for tourID, activityID := range i.TourActivityMap {
		if ctx.Err() != nil {
			break
		}

		idx++
		if p.OnProgress != nil {
			p.OnProgress(idx, total, fmt.Sprintf("photos: %d/%d", idx, total))
		}

		detail, err := i.Client.GetTourDetail(ctx, tourID)
		if err != nil {
			result.fail(ctx, nil, importutil.FailedFileDownload, "", err)
			continue
		}

		// cover_images = photos uploaded directly to the tour by the owner.
		// Komoot does NOT use type "photo" in the timeline; own photos come via cover_images.
		items := detail.Embedded.CoverImages.Embedded.Items
		for _, item := range items {
			if ctx.Err() != nil {
				break
			}

			// cover_images contains only the tour owner's own photos.
			// highlight_id > 0 means the photo was associated with a Highlight by the user — still their own photo, import it.
			imageURL := item.Src
			if imageURL == "" {
				result.Skipped++
				continue
			}

			photoFilename := fmt.Sprintf("komoot-tour-%d-%d.jpg", tourID, item.ID)
			tracker := p.DB.NewImportTracker(ctx, p.UserID, "komoot", photoFilename, nil, batchIDPtr, model.ImportTypePhoto)
			tracker.Processing(ctx)

			data, err := DownloadPhoto(ctx, imageURL)
			if err != nil {
				result.fail(ctx, tracker, importutil.FailedFileDownload, detail.Name, err)
				continue
			}

			// The URL has the extension of the photo; photoFilename always ends in .jpg.
			urlPath, _, _ := strings.Cut(imageURL, "?")
			contentType, _ := photofile.DetectMediaType(data, urlPath)

			photoMeta := importer.PhotoMetadata{
				OriginalFilename: photoFilename,
				ContentType:      contentType,
				SourcePlatform:   "komoot",
			}
			if at := item.Location; at != nil && (at.Lat != 0 || at.Lng != 0) {
				photoMeta.Lat, photoMeta.Lng = &at.Lat, &at.Lng
			}

			photoResult, photoErr := p.ImportService.ProcessPhoto(ctx, p.UserID, activityID, data, photoMeta)
			if photoErr != nil {
				result.fail(ctx, tracker, importutil.FailedEntryNotSaved, detail.Name, photoErr)
				continue
			}

			switch photoResult.Status {
			case "created":
				result.Imported++
				tracker.Completed(ctx, activityID)
			case "duplicate_exact", "duplicate_phash":
				result.Skipped++
				tracker.Skipped(ctx, "duplicate", nil)
			case "replaced":
				result.Imported++
				tracker.Completed(ctx, activityID)
			default:
				tracker.Completed(ctx, activityID)
			}
		}
	}

	slog.Info("komoot photos import done",
		"imported", result.Imported,
		"skipped", result.Skipped,
		"errors", len(result.Errors),
	)
	return result, nil
}
