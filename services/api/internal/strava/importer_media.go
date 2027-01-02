package strava

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/photofile"
)

// MediaImporter imports photos from the Strava export's media/ directory.
// Primary mapping: activities.csv "Medien" column (pipe-separated UUIDs per activity).
// Fallback: EXIF timestamp → nearest activity lookup.
type MediaImporter struct{}

func (m *MediaImporter) Name() string        { return "media" }
func (m *MediaImporter) Description() string { return "Fotos aus dem media/-Verzeichnis" }
func (m *MediaImporter) Priority() int       { return 50 }

func (m *MediaImporter) Detect(src ExportSource) (bool, int, error) {
	return detectCSV(src, "media.csv")
}

func (m *MediaImporter) Import(ctx context.Context, params ImportParams) (*ImportResult, error) {
	result := &ImportResult{}

	rows, err := params.Source.ReadCSV("media.csv")
	if err != nil {
		reason := importutil.SafeErrorReason(err)
		slog.Warn("strava media: cannot read media.csv", "reason", importutil.LogReason(err))
		result.Fail(importutil.FailedFileUnreadable, "media.csv", "media file 1 (csv): "+reason)
		return result, nil
	}
	if len(rows) < 2 {
		return result, nil
	}

	// Build mapping: media UUID (filename without ext) → Skadia activity ID
	// by reading activities.csv "Medien" column (pipe-separated UUID paths).
	uuidToActivityID, ofDeleted, err := buildMediaActivityMap(ctx, params)
	if err != nil {
		return result, err
	}

	hdr := CSVHeader(rows[0])
	total := len(rows) - 1
	slog.Info("strava media: found photos", "count", total, "mapped", len(uuidToActivityID))

	var batchIDPtr *string
	if params.JobID != "" {
		batchIDPtr = &params.JobID
	}

	for i, row := range rows[1:] {
		if ctx.Err() != nil {
			break
		}

		if params.OnProgress != nil {
			params.OnProgress(i+1, total, fmt.Sprintf("media: %d/%d", i+1, total))
		}

		relPath := hdrVal(row, hdr, "Medien-Dateiname")
		if relPath == "" {
			result.Skipped++
			continue
		}

		mediaFmt := importutil.FileFormatFromName(relPath)
		data, err := params.Source.ReadFile(relPath)
		// Keep failed reads visible in the owner's history. Without the content,
		// the extension still distinguishes a video from a photo.
		contentType, _ := photofile.DetectMediaType(data, relPath)
		importType := model.ImportTypePhoto
		if isVideoContentType(contentType) {
			importType = model.ImportTypeVideo
		}
		tracker := params.DB.NewImportTracker(ctx, params.UserID, "strava", "", nil, batchIDPtr, importType)
		if err != nil {
			reason := importutil.SafeErrorReason(err)
			slog.Warn("strava media: cannot read photo", "module", "media", "row", i+1, "format", mediaFmt, "reason", importutil.LogReason(err))
			result.Fail(importutil.FailedFileUnreadable, relPath, fmt.Sprintf("media row %d (%s): %s", i+1, mediaFmt, reason))
			tracker.Error(ctx, err)
			continue
		}
		tracker.Processing(ctx)

		// Without an activity from the "Medien" column of activities.csv, the
		// import looks for one by the time of the photo.
		activityID := uuidToActivityID[mediaUUID(relPath)]
		photoMeta := importer.PhotoMetadata{
			OriginalFilename: filepath.Base(relPath),
			ContentType:      contentType,
			SourcePlatform:   "strava",
		}

		if activityID != "" {
			photoResult, processErr := params.ImportService.ProcessPhotoWithOptions(ctx, params.UserID, activityID, data, photoMeta, importer.PhotoProcessOptions{ListedByService: true})
			if processErr != nil {
				reason := importutil.SafeErrorReason(processErr)
				slog.Warn("strava media: ProcessPhoto failed", "module", "media", "row", i+1, "format", mediaFmt, "reason", importutil.LogReason(processErr))
				result.Fail(importutil.FailedEntryNotSaved, relPath, fmt.Sprintf("media row %d (%s): %s", i+1, mediaFmt, reason))
				tracker.Error(ctx, errors.New(reason))
				continue
			}
			switch photoResult.Status {
			case "duplicate_exact", "duplicate_phash":
				result.Skipped++
				if photoResult.Moved {
					tracker.Completed(ctx, activityID)
				} else {
					tracker.Skipped(ctx, "duplicate", nil)
				}
			default:
				result.Imported++
				tracker.Completed(ctx, activityID)
			}
		} else {
			orphanResult, orphanErr := params.ImportService.ProcessOrphanPhotoWithOptions(ctx, params.UserID, data, photoMeta,
				importer.PhotoProcessOptions{LeaveOut: ofDeleted[mediaUUID(relPath)], Tracker: tracker})
			if orphanErr != nil {
				reason := importutil.SafeErrorReason(orphanErr)
				slog.Warn("strava media: ProcessOrphanPhoto failed", "module", "media", "row", i+1, "format", mediaFmt, "reason", importutil.LogReason(orphanErr))
				result.Fail(importutil.FailedEntryNotSaved, relPath, fmt.Sprintf("media row %d (%s): %s", i+1, mediaFmt, reason))
				tracker.Error(ctx, errors.New(reason))
				continue
			}
			switch orphanResult.Status {
			case "queued":
				result.Imported++ // The entry already waits for the question.
			case "matched":
				result.Imported++
				tracker.Completed(ctx, orphanResult.ActivityID)
			case "left_out":
				result.LeaveOut(ctx, tracker, importutil.ReviewMediaDeleted, "")
			default:
				result.Skipped++
				tracker.Skipped(ctx, "duplicate", nil)
			}
		}
	}

	slog.Info("strava media import done",
		"imported", result.Imported,
		"skipped", result.Skipped,
		"errors", len(result.Errors),
	)
	return result, nil
}

// buildMediaActivityMap reads activities.csv and returns a map from media UUID
// (filename stem, e.g. "e0e0e0e0-0007-4000-8000-000000000007") to Skadia activity ID.
// Media claimed by rows of different activities is left out. ofDeleted is the
// media that only belongs to activities the account deleted.
func buildMediaActivityMap(ctx context.Context, params ImportParams) (m map[string]string, ofDeleted map[string]bool, err error) {
	m, ofDeleted = map[string]string{}, map[string]bool{}
	if params.DB == nil {
		return m, ofDeleted, nil
	}

	rows, err := params.Source.ReadCSV("activities.csv")
	if err != nil || len(rows) < 2 {
		return m, ofDeleted, nil
	}

	hdr := CSVHeader(rows[0])
	// csvHeader aliases ensure both German and English column names work.
	medienCol, hasMediaCol := hdr["Medien"]
	stravaIDCol, hasIDCol := hdr["Aktivitäts-ID"]
	if !hasMediaCol || !hasIDCol {
		slog.Debug("strava media: activities.csv missing Medien/Aktivitäts-ID columns for media mapping")
		return m, ofDeleted, nil
	}

	deleted, err := deletedActivities(ctx, params, newExportRecordings(params.Source, rows[1:], hdr).rows)
	if err != nil {
		return nil, nil, err
	}
	for _, row := range rows[1:] {
		if ctx.Err() != nil {
			break
		}
		stravaIDStr := colVal(row, stravaIDCol)
		mediaCell := colVal(row, medienCol)
		if stravaIDStr == "" || mediaCell == "" {
			continue
		}

		stravaID, err := strconv.ParseInt(stravaIDStr, 10, 64)
		if err != nil {
			continue
		}

		// Without an imported activity the row still claims its media.
		actID, err := params.DB.GetActivityIDByStravaID(ctx, params.UserID, stravaID)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			slog.Warn("strava media: activity lookup failed", "reason", importutil.LogReason(err))
		}

		for path := range strings.SplitSeq(mediaCell, "|") {
			path = strings.TrimSpace(path)
			if path == "" {
				continue
			}
			owner, media := actID, mediaUUID(path)
			if deleted[stravaID] {
				ofDeleted[media] = true
				continue
			}
			if other, claimed := m[media]; claimed && other != actID {
				owner = ""
			}
			m[media] = owner
		}
	}
	maps.DeleteFunc(ofDeleted, func(media string, _ bool) bool { _, claimed := m[media]; return claimed })
	maps.DeleteFunc(m, func(_, owner string) bool { return owner == "" })
	return m, ofDeleted, nil
}

// mediaUUID returns the filename stem (UUID without extension) from a media path.
func mediaUUID(relPath string) string {
	base := filepath.Base(relPath)
	ext := filepath.Ext(base)
	return strings.TrimSuffix(base, ext)
}

// isVideoContentType reports whether the given MIME type represents a video.
func isVideoContentType(ct string) bool {
	return strings.HasPrefix(ct, "video/")
}
