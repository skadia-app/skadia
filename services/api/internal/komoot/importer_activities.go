package komoot

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/fitimport"
	"github.com/skadia-app/skadia/services/api/internal/gpximport"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/importmetrics"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

// ActivitiesImporter imports recorded tours (tour_recorded) from the Komoot API.
type ActivitiesImporter struct {
	Client *Client
}

func (i *ActivitiesImporter) Name() string        { return "activities" }
func (i *ActivitiesImporter) Description() string { return "Aufgezeichnete Touren" }
func (i *ActivitiesImporter) Priority() int       { return 20 }

// KomootImportParams bundles everything the Komoot importers need.
type KomootImportParams struct {
	DB            *database.DB
	ShadowFS      shadowfs.ShadowFS // nil when not configured
	ImportService *importer.Service // centralised duplicate detection + insert
	UserID        string
	BatchID       string  // correlates all import_log entries for one import run
	TourIDs       []int64 // nil/empty = all tours
	Options       importer.ImportOptions
	OnProgress    func(current, total int, msg string)
}

// KomootImportResult summarises the outcome of an import run.
type KomootImportResult struct {
	importutil.ImportResult
	TourActivityMap map[int64]string // komoot_tour_id → activity.ID (for photo importer)
}

// Keep item names, identifiers and download addresses out of diagnostics.
func (r *KomootImportResult) fail(ctx context.Context, tracker *database.ImportTracker, reason, name string, err error) {
	r.Fail(reason, name, importutil.SafeErrorReason(err))
	slog.Warn("komoot import: item failed", "failure", reason, "reason", importutil.LogReason(err))
	if tracker != nil {
		tracker.Error(ctx, err)
	}
}

// Import fetches all tour_recorded tours from Komoot and imports them as activities.
func (i *ActivitiesImporter) Import(ctx context.Context, p KomootImportParams) (*KomootImportResult, error) {
	ctx, saveProfile := importer.CollectRecordingProfiles(ctx, p.DB, p.UserID, false)
	defer saveProfile()

	result := &KomootImportResult{
		TourActivityMap: make(map[int64]string),
	}

	// A later page can fail. What is listed by then is imported all the same.
	tours, listErr := i.listActivityTours(ctx, p)

	// Filter to tour_recorded only, and optionally to specific TourIDs
	var recorded []Tour
	for _, t := range tours {
		if t.Type != "tour_recorded" {
			continue
		}
		if len(p.TourIDs) > 0 && !containsID(p.TourIDs, t.ID) {
			continue
		}
		recorded = append(recorded, t)
	}

	deleted, err := deletedTours(ctx, p, database.KomootTour, recorded)
	if err != nil {
		return result, fmt.Errorf("komoot activities: %w", err)
	}

	total := len(recorded)
	slog.Info("komoot activities: found tours to import", "count", total)

	for idx, tour := range recorded {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		if p.OnProgress != nil {
			p.OnProgress(idx+1, total, fmt.Sprintf("activities: %d/%d", idx+1, total))
		}

		// --- Import log tracking ---
		logFilename := fmt.Sprintf("%d", tour.ID)
		var batchIDPtr *string
		if p.BatchID != "" {
			batchIDPtr = &p.BatchID
		}
		tracker := p.DB.NewImportTracker(ctx, p.UserID, "komoot", logFilename, nil, batchIDPtr, model.ImportTypeActivity)
		tracker.Processing(ctx)

		// Date filter
		if !p.Options.InDateRange(tour.Date) {
			result.Skipped++
			tracker.Skipped(ctx, "date_filtered", nil)
			continue
		}

		name := func() string { return tour.Name }
		if deleted[tour.ID] {
			result.SkipDeleted(ctx, tracker, importer.ErrDeletedRecording, name)
			continue
		}

		// Download FIT (preferred) or GPX
		fileBytes, format, err := i.Client.DownloadFIT(ctx, tour.ID)
		if err != nil {
			result.fail(ctx, tracker, importutil.FailedFileDownload, tour.Name, err)
			continue
		}

		// The download endpoint names the requested format; the bytes decide
		// among the formats this importer parses.
		if detected := importutil.DetectContentFormat(fileBytes); detected == "fit" || detected == "gpx" {
			format = detected
		}

		// Compute file hash for dedup
		sum := sha256.Sum256(fileBytes)
		hashStr := hex.EncodeToString(sum[:])
		tracker.SetFileHash(ctx, hashStr)

		var sessions []*model.ActivityData
		if format == "fit" {
			filename := fmt.Sprintf("%d.%s", tour.ID, format)
			sessions, err = fitimport.ParseMultiSessionFIT(fileBytes, filename)
			if errors.Is(err, fitimport.ErrInvalidMultisport) {
				result.fail(ctx, tracker, importutil.FailedFileUnreadable, tour.Name, err)
				continue
			}
			if err != nil {
				sessions = nil
			}
			if len(sessions) > 1 {
				for _, leg := range sessions {
					applyTourMetadata(leg, tour)
				}
				store := importer.RecordingStore(p.ShadowFS, p.UserID, filename, hashStr, fileBytes, importer.MultisportActivitySchemaTagsInput(format, "komoot", sessions))
				ms, msErr := p.ImportService.ProcessMultisport(ctx, p.UserID, sessions, fileBytes, hashStr, format, filename,
					importer.ImportMetadata{SaveOriginal: store, KomootTourID: tour.ID, RecordingTitle: tour.Name, SourcePlatform: "komoot", ConflictStrategy: p.Options.ConflictStrategy, SkipDeleted: !p.Options.IncludeDeleted})
				if ms != nil {
					result.TourActivityMap[tour.ID] = ms.ParentID
				}
				if result.SkipDeleted(ctx, tracker, msErr, name) {
					continue
				}
				if msErr != nil {
					result.fail(ctx, tracker, importutil.ActivitySaveFailure(msErr), tour.Name, msErr)
					continue
				}
				tracker.KeptEdits(ms.EditsKept)
				for range ms.DeletedLegs {
					importutil.AddReview(&result.Review, importutil.ReviewDeleted, tour.Name)
				}
				result.ReportMultisport(ctx, tracker, ms)
				continue
			}
		}
		var data *model.ActivityData
		var platformMapping SportMapping
		var platformMapped, summaryOnly bool
		if len(sessions) == 1 {
			data = sessions[0]
			platformMapping, platformMapped = normalizedKomootSportMappingWithRecorder(tour.Sport, importmetrics.RecordUnmappedSport, "user_id", p.UserID)
		} else {
			data, platformMapping, platformMapped, summaryOnly = activityDataFromKomootTourWithRecorder(tour, fileBytes, format, p.UserID, importmetrics.RecordUnmappedSport)
		}

		meta := importer.ImportMetadata{SummaryOnly: summaryOnly, KomootTourID: tour.ID, SourcePlatform: "komoot", ConflictStrategy: p.Options.ConflictStrategy, PreserveExistingSport: true, SkipDeleted: !p.Options.IncludeDeleted}
		if platformMapped {
			meta.PlatformSport = reportedSport(platformMapping)
			meta.PlatformSport.Apply(data)
		}

		applyTourMetadata(data, tour)
		data.FileHash = hashStr
		data.FileFormat = format
		filename := fmt.Sprintf("%d.%s", tour.ID, format)
		meta.SaveOriginal = importer.RecordingStore(p.ShadowFS, p.UserID, filename, hashStr, fileBytes, importer.ActivitySchemaTagsInputFromData(format, "komoot", data))
		meta.PrepareFirstImport = func(ctx context.Context, id string) error {
			if tour.Name == "" {
				return nil
			}
			return p.DB.UpdateEnrichmentFields(ctx, id, map[string]any{"title": tour.Name})
		}
		actResult, processErr := p.ImportService.FinishActivity(ctx, p.UserID, data, fileBytes, format, filename, meta)
		if actResult != nil {
			// The photo importer also needs IDs of duplicate tours.
			result.TourActivityMap[tour.ID] = actResult.ActivityID
			tracker.KeptEdits(actResult.EditsKept)
		}
		if result.SkipDeleted(ctx, tracker, processErr, name) {
			continue
		}
		if processErr != nil {
			failure := importutil.ActivitySaveFailure(processErr)
			if importer.PendingProcessing(processErr) {
				failure = importutil.FailedProcessing
			}
			result.fail(ctx, tracker, failure, tour.Name, processErr)
			continue
		}
		result.ReportActivity(ctx, tracker, actResult, nil)
	}

	slog.Info("komoot activities import done",
		"imported", result.Imported, "updated", result.Updated,
		"skipped", result.Skipped,
		"errors", len(result.Errors),
	)
	if listErr != nil {
		return result, fmt.Errorf("komoot activities: list tours: %w", listErr)
	}
	return result, nil
}

// A tour has one visibility and source. Its legs keep their own sports.
func applyTourMetadata(data *model.ActivityData, tour Tour) {
	data.Visibility = "private"
	if tour.Status == "public" {
		data.Visibility = "public"
	}
	data.Source = "Komoot"
}

func activityDataFromKomootTourWithRecorder(tour Tour, fileBytes []byte, format, userID string, recordUnmappedSport func(importmetrics.Source)) (*model.ActivityData, SportMapping, bool, bool) {
	var data *model.ActivityData
	var err error
	switch format {
	case "fit":
		data, err = fitimport.ParseFIT(bytes.NewReader(fileBytes), fmt.Sprintf("%d.fit", tour.ID))
	case "gpx":
		data, err = gpximport.ParseGPX(bytes.NewReader(fileBytes), fmt.Sprintf("%d.gpx", tour.ID))
	}
	platformMapping, platformMapped := normalizedKomootSportMappingWithRecorder(tour.Sport, recordUnmappedSport, "user_id", userID)
	summaryOnly := err != nil || data == nil
	if summaryOnly {
		slog.Warn("komoot activities: parse failed", "format", format, "reason", importutil.LogReason(err))
		data = tourToActivityDataFromMapping(tour, platformMapping, platformMapped)
	}
	return data, platformMapping, platformMapped, summaryOnly
}

// tourToActivityData converts Komoot tour metadata to a minimal ActivityData.
// Used as fallback when FIT/GPX parsing fails.
func tourToActivityData(tour Tour) *model.ActivityData {
	mapping, ok := normalizedKomootSportMapping(tour.Sport)
	return tourToActivityDataFromMapping(tour, mapping, ok)
}

func tourToActivityDataFromMapping(tour Tour, mapping SportMapping, mapped bool) *model.ActivityData {
	data := &model.ActivityData{
		Source:    "Komoot",
		StartedAt: tour.Date,
	}
	if mapped {
		data.SportType = mapping.SportType
		data.SubType = mapping.SubType
		data.IsElectric = mapping.IsElectric
		data.IsIndoor = mapping.IsIndoor
		data.IsVirtual = mapping.IsVirtual
	} else {
		data.SportType = "unknown"
	}
	if tour.Distance > 0 {
		data.DistanceM = tour.Distance
		data.TotalsOrigins.Distance = model.OriginPlatform
	}
	if tour.ElevationUp > 0 {
		data.ElevationGainM = tour.ElevationUp
		data.TotalsOrigins.Elevation = model.OriginPlatform
	}
	if tour.Duration > 0 {
		data.ElapsedTimeS = int(tour.Duration)
		data.MovingTimeS = int(tour.Duration)
		data.TotalsOrigins.MovingTime = model.OriginPlatform
		data.TotalsOrigins.MovingTimeIsElapsedFallback = true
	}
	if tour.TimeInMotion > 0 {
		data.MovingTimeS = int(tour.TimeInMotion)
		data.TotalsOrigins.MovingTime = model.OriginPlatform
		data.TotalsOrigins.MovingTimeIsElapsedFallback = false
	}
	activityutil.ApplySummaryTimes(data)
	return data
}

func normalizedKomootSportMapping(komootSport string, logAttrs ...any) (SportMapping, bool) {
	return normalizedKomootSportMappingWithRecorder(komootSport, importmetrics.RecordUnmappedSport, logAttrs...)
}

func normalizedKomootSportMappingWithRecorder(komootSport string, recordUnmappedSport func(importmetrics.Source), logAttrs ...any) (SportMapping, bool) {
	resolved, err := sport.ResolveSport(sport.ResolveInput{Source: sport.SourceKomoot, RawSport: komootSport})
	if err != nil || !resolved.Resolved {
		attrs := []any{"source", "komoot", "raw_sport", strings.TrimSpace(komootSport)}
		attrs = append(attrs, logAttrs...)
		slog.Warn("komoot: unmapped sport type", attrs...)
		recordUnmappedSport(importmetrics.SourceKomoot)
		return SportMapping{}, false
	}
	modifiers := sport.ApplyModifierPatch(sport.ModifierValues{}, resolved.Patch)
	return SportMapping{
		SportType:  resolved.Tuple.SportType,
		SubType:    resolved.Tuple.SubType,
		IsElectric: modifiers.IsElectric,
		IsIndoor:   modifiers.IsIndoor,
		IsVirtual:  modifiers.IsVirtual,
	}, true
}

// reportedSport returns the sport of a tour. The recorded sport wins a
// contradiction, but a file without a sport takes over the one of the tour.
func reportedSport(mapping SportMapping) *importer.PlatformSport {
	return &importer.PlatformSport{Source: "komoot", Reported: importer.SportSnapshot{
		Sport: mapping.SportType, SubType: mapping.SubType,
		IsElectric: mapping.IsElectric, IsIndoor: mapping.IsIndoor, IsVirtual: mapping.IsVirtual,
	}}
}

// A replacement or an explicit selection needs known tours too. Only an
// ordinary sync leaves them out after the first page.
func (i *ActivitiesImporter) listActivityTours(ctx context.Context, p KomootImportParams) ([]Tour, error) {
	if p.Options.ConflictStrategy == importer.StrategyReplaceAll || p.Options.DateFrom != nil || p.Options.DateUntil != nil || len(p.TourIDs) > 0 {
		return i.Client.ListTours(ctx, nil)
	}
	knownIDs, err := buildKnownKomootIDs(ctx, p.DB, p.UserID)
	if err != nil {
		slog.Warn("komoot activities: cannot build known IDs set", "reason", importutil.LogReason(err))
		knownIDs = nil
	}
	return i.Client.ListTours(ctx, knownIDs)
}

// ListedTours returns what identifies the tours in the list. Only recorded ones
// have a period.
func ListedTours(tours []Tour) []database.ListedEntry {
	entries := make([]database.ListedEntry, len(tours))
	for i, tour := range tours {
		entries[i].ID = tour.ID
		if tour.Type == "tour_recorded" && !tour.Date.IsZero() {
			entries[i].Start, entries[i].End = tour.Date, tour.Date.Add(time.Duration(tour.Duration)*time.Second)
		}
	}
	return entries
}

// deletedTours returns the tours that the import leaves out because the account
// deleted what was imported from them.
func deletedTours(ctx context.Context, p KomootImportParams, kind database.EntryKind, tours []Tour) (map[int64]bool, error) {
	if p.Options.IncludeDeleted {
		return nil, nil
	}
	return p.DB.DeletedEntries(ctx, p.UserID, kind, ListedTours(tours))
}

// buildKnownKomootIDs fetches all known komoot_tour_ids for a user (for incremental sync).
func buildKnownKomootIDs(ctx context.Context, db *database.DB, userID string) (map[int64]bool, error) {
	rows, err := db.Pool.Query(ctx,
		// An interrupted import already has its activity. Its tour counts as
		// known only once a retry has completed it.
		`SELECT komoot_tour_id FROM activities WHERE user_id = $1 AND komoot_tour_id IS NOT NULL AND import_pending_hash IS NULL`,
		userID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := map[int64]bool{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err == nil {
			result[id] = true
		}
	}
	return result, rows.Err()
}

// containsID checks if id is in ids.
func containsID(ids []int64, id int64) bool {
	return slices.Contains(ids, id)
}
