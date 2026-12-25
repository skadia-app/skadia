package strava

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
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
	uuidToActivityID := buildMediaActivityMap(ctx, params)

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
		// Keep failed reads visible in the owner's history. If reading fails,
		// the extension still distinguishes a video from a photo.
		contentType := detectMediaContentType(data, relPath)
		isVideo := isVideoContentType(contentType)
		importType := model.ImportTypePhoto
		if isVideo {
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

		// EXIF: extract taken_at and GPS coords (only for images, not videos).
		var takenAt *time.Time
		var lat, lng *float64
		if !isVideo {
			takenAt, lat, lng = importutil.ExtractEXIF(data, contentType)
		}

		// Primary: look up activity via activities.csv Medien mapping
		var activityID string
		uuid := mediaUUID(relPath)
		if actID, ok := uuidToActivityID[uuid]; ok {
			activityID = actID
		}

		// Fallback: match by EXIF timestamp if no direct mapping found
		if activityID == "" && takenAt != nil && params.DB != nil {
			if actID, err := params.DB.FindActivityIDAtTime(ctx, params.UserID, *takenAt); err == nil && actID != "" {
				activityID = actID
			}
		}

		// Determine location source
		locationSource := ""
		if lat != nil {
			locationSource = "exif"
		} else if activityID != "" {
			locationSource = "activity_track"
		}

		photoMeta := importer.PhotoMetadata{
			OriginalFilename: filepath.Base(relPath),
			ContentType:      contentType,
			TakenAt:          takenAt,
			Lat:              lat,
			Lng:              lng,
			LocationSource:   locationSource,
			SourcePlatform:   "strava",
		}

		if activityID != "" {
			photoResult, processErr := params.ImportService.ProcessPhoto(ctx, params.UserID, activityID, data, photoMeta)
			moved := false
			// Without links to the legs, photos came to the recording or, by
			// their time, to any leg.
			if processErr == nil && photoResult.Status == "duplicate_exact" && uuidToActivityID[uuid] != "" {
				moved, processErr = params.DB.MoveImportedPhotoToLeg(ctx, params.UserID, photoResult.PhotoID, activityID, photoMeta.OriginalFilename)
			}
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
				if moved {
					tracker.Completed(ctx, activityID)
				} else {
					tracker.Skipped(ctx, "duplicate", nil)
				}
			default:
				result.Imported++
				tracker.Completed(ctx, activityID)
			}
		} else {
			orphanResult, orphanErr := params.ImportService.ProcessOrphanPhoto(ctx, params.UserID, data, photoMeta)
			if orphanErr != nil {
				reason := importutil.SafeErrorReason(orphanErr)
				slog.Warn("strava media: ProcessOrphanPhoto failed", "module", "media", "row", i+1, "format", mediaFmt, "reason", importutil.LogReason(orphanErr))
				result.Fail(importutil.FailedEntryNotSaved, relPath, fmt.Sprintf("media row %d (%s): %s", i+1, mediaFmt, reason))
				tracker.Error(ctx, errors.New(reason))
				continue
			}
			switch orphanResult.Status {
			case "queued":
				result.Imported++
				tracker.Queued(ctx, orphanResult.QueueEntryID)
			case "matched":
				result.Imported++
				tracker.Completed(ctx, orphanResult.ActivityID)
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
// Media claimed by rows of different activities is left out.
func buildMediaActivityMap(ctx context.Context, params ImportParams) map[string]string {
	m := make(map[string]string)
	if params.DB == nil {
		return m
	}

	rows, err := params.Source.ReadCSV("activities.csv")
	if err != nil || len(rows) < 2 {
		return m
	}

	hdr := CSVHeader(rows[0])
	// csvHeader aliases ensure both German and English column names work.
	medienCol, hasMediaCol := hdr["Medien"]
	stravaIDCol, hasIDCol := hdr["Aktivitäts-ID"]
	if !hasMediaCol || !hasIDCol {
		slog.Debug("strava media: activities.csv missing Medien/Aktivitäts-ID columns for media mapping")
		return m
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
			if other, claimed := m[media]; claimed && other != actID {
				owner = ""
			}
			m[media] = owner
		}
	}
	maps.DeleteFunc(m, func(_, owner string) bool { return owner == "" })
	return m
}

// mediaUUID returns the filename stem (UUID without extension) from a media path.
func mediaUUID(relPath string) string {
	base := filepath.Base(relPath)
	ext := filepath.Ext(base)
	return strings.TrimSuffix(base, ext)
}

// detectMediaContentType determines the MIME type from file bytes, falling back to
// extension-based detection for formats that http.DetectContentType cannot identify
// (HEIC, JXL, some video containers).
func detectMediaContentType(data []byte, filename string) string {
	// Use at most 512 bytes for sniffing (http.DetectContentType requirement).
	sniff := data
	if len(sniff) > 512 {
		sniff = sniff[:512]
	}
	ct := http.DetectContentType(sniff)

	if ct == "application/octet-stream" || ct == "text/plain; charset=utf-8" {
		switch strings.ToLower(filepath.Ext(filename)) {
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
		}
	}
	return ct
}

// isVideoContentType reports whether the given MIME type represents a video.
func isVideoContentType(ct string) bool {
	return strings.HasPrefix(ct, "video/")
}
