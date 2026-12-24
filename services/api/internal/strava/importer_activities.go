package strava

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/activityutil"
	"github.com/skadia-app/skadia/services/api/internal/fitimport"
	"github.com/skadia-app/skadia/services/api/internal/gpximport"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/importmetrics"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
	"github.com/skadia-app/skadia/services/api/internal/sidecar"
	"github.com/skadia-app/skadia/services/api/internal/sport"
	"github.com/skadia-app/skadia/services/api/internal/tcximport"
)

// maxStravaFileSize is the maximum decompressed size accepted from a Strava gzip file (500 MB).
const maxStravaFileSize = 500 << 20

// ActivitiesImporter reads activity CSV and imports FIT/GPX files from a Strava export.
//
// activities.csv structure (German headers, German number format):
//
//	Column 0:  Aktivitäts-ID
//	Column 1:  Aktivitätsdatum  — "DD.MM.YYYY, HH:MM:SS"
//	Column 2:  Name der Aktivität
//	Column 3:  Aktivitätsart
//	Column 4:  Aktivitätsbeschreibung
//	Column 12: Dateiname        — e.g. "activities/12345678.gpx.gz"
//	Column 16: Bewegungszeit    — seconds (may be float "2497.0")
//	Column 17: Distanz          — metres (may be float "4045.7")
//	Column 20: Höhenzunahme     — elevation gain metres
//	Column 31: Durchschnittliche Herzfrequenz
//	Column 30: Max. Herzfrequenz (second occurrence)
//	Column 33: Durchschnittliche Watt
//	Column 32: Max. Watt
//	Column 34: Kalorien
//	Column 18: Höchstgeschw.    — m/s
//	Column 19: Durchschn. Geschwindigkeit — m/s
//	Column 36: Durchschnittliche Temperatur — °C
//	Column 55: Wetterlage
//	Column 56: Wetter: Temperatur — °C
//	Column 59: Luftfeuchtigkeit  — 0-1 fraction
//	Column 61: Windgeschwindigkeit — m/s
type ActivitiesImporter struct{}

func (a *ActivitiesImporter) Name() string        { return "activities" }
func (a *ActivitiesImporter) Description() string { return "Aktivitäten (FIT/GPX aus activities.csv)" }
func (a *ActivitiesImporter) Priority() int       { return 30 }

func (a *ActivitiesImporter) Detect(src ExportSource) (bool, int, error) {
	return detectCSV(src, "activities.csv")
}

// Keep a present but unreadable CSV selectable so Import can report the
// failure. Missing optional modules remain unavailable during discovery.
func detectCSV(src ExportSource, name string) (bool, int, error) {
	rows, err := src.ReadCSV(name)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, 0, nil
		}
		return true, 0, errors.New(importutil.SafeErrorReason(err))
	}
	return len(rows) > 1, max(0, len(rows)-1), nil
}

func (a *ActivitiesImporter) Import(ctx context.Context, params ImportParams) (*ImportResult, error) {
	result := &ImportResult{}

	rows, err := params.Source.ReadCSV("activities.csv")
	if err != nil {
		reason := importutil.SafeErrorReason(err)
		slog.Warn("strava activities: cannot read activities.csv", "reason", importutil.LogReason(err))
		result.Fail(importutil.FailedFileUnreadable, "activities.csv", "activity file 1 (csv): "+reason)
		return result, nil
	}
	if len(rows) < 2 {
		return result, nil
	}

	hdr := CSVHeader(rows[0])
	distance2Idx := findNthColMulti(rows[0], 2, "Distanz", "Distance")
	maxHRCols := findCols(rows[0], "Max. Herzfrequenz", "Max Heart Rate")
	commuteCols := findCols(rows[0], "Pendeln", "Commute")
	recordings := newExportRecordings(params.Source, rows[1:], hdr)
	total := len(rows) - 1

	slog.Info("strava activities: found rows", "count", total)

	gearByName, err := stravaGearLookup(ctx, params)
	if err != nil {
		return result, err
	}
	gearNumbers := stravaGearNumbers(rows[1:], hdr)
	account, err := importutil.LoadGear(ctx, params.DB, params.UserID)
	if err != nil {
		return result, err
	}
	canAsk, err := params.DB.WorkshopTakenOver(ctx, params.UserID)
	if err != nil {
		return result, err
	}

	// The first activity of a recording is the one to create it.
	for done, entry := range recordings.rows {
		i, row := entry.index, rows[entry.index+1]
		if err := ctx.Err(); err != nil {
			return result, err
		}
		if params.OnProgress != nil {
			params.OnProgress(done+1, total, fmt.Sprintf("activities: %d/%d", done+1, total))
		}

		// --- Import log tracking ---
		var batchIDPtr *string
		if params.JobID != "" {
			batchIDPtr = &params.JobID
		}
		tracker := params.DB.NewImportTracker(ctx, params.UserID, "strava", "", nil, batchIDPtr, model.ImportTypeActivity)
		tracker.Processing(ctx)

		stravaID, startedAt, filename := entry.id, entry.start, entry.file
		if startedAt.IsZero() {
			slog.Warn("strava activities: cannot parse date", "module", "activities", "row", i+1, "reason", "invalid date format")
			result.Skipped++
			tracker.Skipped(ctx, "date_parse_error", nil)
			continue
		}

		// --- Date filter ---
		if !params.Options.InDateRange(startedAt) {
			result.Skipped++
			tracker.Skipped(ctx, "date_filtered", nil)
			continue
		}

		activityName := hdrVal(row, hdr, "Name der Aktivität")
		labelOf := func(activityID string) func() string {
			return entry.label(ctx, params, activityID)
		}
		label := labelOf("")()

		gearNames := stravaActivityGearNames(row, hdr)
		if len(gearNames) == 1 {
			gearNames = append(gearNames, gearNumbers[gearNames[0]]...)
		}
		recordedGear, gearCandidates, err := resolveStravaActivityGear(gearNames, gearByName)
		if err != nil {
			slog.Warn("strava activities: gear lookup failed", "module", "activities", "row", i+1, "reason", importutil.LogReason(err))
			result.Fail(importutil.FailedEntryNotSaved, label, fmt.Sprintf("activity gear row %d: %s", i+1, importutil.SafeErrorReason(err)))
			tracker.Error(ctx, err)
			continue
		}
		// Open gear is proposed if the account can be asked about it.
		gearOpen := len(gearNames) > 0 && recordedGear == "" && (!canAsk || len(gearCandidates) == 0)
		if gearOpen && len(gearCandidates) == 0 {
			slog.Debug("strava activities: gear not found for activity assignment", "module", "activities", "row", i+1)
		}

		// --- Build ActivityData ---
		description := hdrVal(row, hdr, "Aktivitätsbeschreibung")
		sportStr := hdrVal(row, hdr, "Aktivitätsart")
		sportFields, err := normalizeStravaSportFields(sportStr, i+1)
		if err != nil {
			slog.Warn("strava activities: cannot normalize sport type", "source", "strava", "row", i+1, "reason", importutil.LogReason(err))
			result.Skipped++
			tracker.Skipped(ctx, "sport_type_error", nil)
			continue
		}
		tags := stravaTags(row, hdr)
		sportFields.applyElectricTag(tags)
		sportType, subType := sportFields.SportType, sportFields.SubType
		isElectric := sportFields.IsElectric
		isVirtual := sportFields.IsVirtual
		isCommute := isStravaCommute(row, commuteCols, tags)

		// Distances: column 17 is metres
		distanceM, _ := parseGermanFloat(hdrVal(row, hdr, "Distanz"))
		// But multiple "Distanz"/"Distance" columns exist — use the 2nd explicitly for metres.
		if distance2Idx >= 0 {
			if v, ok := parseNumber(colVal(row, distance2Idx)); ok {
				distanceM = v
			}
		}

		// Elevation gain
		elevGainM, _ := parseGermanFloat(hdrVal(row, hdr, "Höhenzunahme"))
		elevLossM, _ := parseGermanFloat(hdrVal(row, hdr, "Höhenunterschied"))
		// Max / min elevation
		maxElevM, hasMaxElev := parseGermanFloat(hdrVal(row, hdr, "Max. Höhe"))
		minElevM, hasMinElev := parseGermanFloat(hdrVal(row, hdr, "Min. Höhe"))

		// Speed
		maxSpeedMS, _ := parseGermanFloat(hdrVal(row, hdr, "Höchstgeschw."))
		avgSpeedMS, _ := parseGermanFloat(hdrVal(row, hdr, "Durchschnittliche Geschwindigkeit"))

		avgHR, _ := parseNumber(hdrVal(row, hdr, "Durchschnittliche Herzfrequenz"))
		maxHR, otherMaxHR := stravaMaxHeartRates(row, maxHRCols)

		// Power: intentionally not read from CSV — Strava often estimates power
		// even without a power meter. Values are taken from the activity file only.

		// Cadence
		avgCadence, _ := parseGermanFloat(hdrVal(row, hdr, "Durchschnittliche Trittfrequenz"))

		// Calories
		calories, _ := parseGermanInt(hdrVal(row, hdr, "Kalorien"))

		// Temperature
		avgTempC, hasTempC := parseGermanFloat(hdrVal(row, hdr, "Durchschnittliche Temperatur"))

		// TSS (from training load if available)
		tss, _ := parseGermanFloat(hdrVal(row, hdr, "Trainingsbelastung"))

		isIndoor := sportFields.IsIndoor || sport.IsIndoor(sportType, subType)

		// Build base ActivityData (will be enriched if GPS file exists)
		data := &model.ActivityData{
			Source:     "Strava",
			SportType:  sportType,
			SubType:    subType,
			IsElectric: isElectric,
			IsVirtual:  isVirtual,
			IsCommute:  isCommute,
			StartedAt:  startedAt,
		}
		if activityName != "" {
			data.Title = activityName
		}
		// The stored summary keeps the text only in its source fields.
		data.Description = description

		// Numeric fields from CSV
		applyCSVTimes(data, row, hdr)
		if distanceM > 0 {
			data.DistanceM = distanceM
			data.TotalsOrigins.Distance = model.OriginPlatform
		}
		if elevGainM > 0 {
			data.ElevationGainM = elevGainM
			data.TotalsOrigins.Elevation = model.OriginPlatform
		}
		if elevLossM > 0 {
			data.ElevationLossM = elevLossM
		}
		if hasMaxElev {
			data.MaxElevationM = maxElevM
		}
		if hasMinElev {
			data.MinElevationM = minElevM
		}
		if maxSpeedMS > 0 {
			data.MaxSpeedMS = maxSpeedMS
		}
		if avgSpeedMS > 0 {
			data.AvgSpeedMS = avgSpeedMS
		}
		if avgHR > 0 {
			data.AvgHeartRate = avgHR
		}
		if maxHR > 0 {
			data.MaxHeartRate = maxHR
		}
		if avgCadence > 0 {
			data.AvgCadence = avgCadence
		}
		if calories > 0 {
			data.TotalCalories = calories
		}
		if hasTempC {
			data.AvgTemperatureC = avgTempC
		}
		if tss > 0 {
			data.TSS = tss
		}
		data.IsIndoor = isIndoor
		data.Reported = reportedValues(data, otherMaxHR)

		var fileBytes []byte
		var format, storedName string
		importMeta := importer.ImportMetadata{
			StravaActivityID:      stravaID,
			SourcePlatform:        "strava",
			ConflictStrategy:      params.Options.ConflictStrategy,
			PreserveExistingSport: true,
		}
		reported := reportedSport(data)

		// Preserve the CSV fallback, but expose a failed track in both the
		// module result and the history of a successfully imported activity.
		var trackWarning error
		warnTrack := func(fileFormat string, cause error) {
			reason := importutil.SafeErrorReason(cause)
			slog.Warn("strava activities: using CSV metadata only",
				"module", "activities", "row", i+1, "format", fileFormat, "reason", reason)
			result.Fail(importutil.FailedFileUnreadable, filename, fmt.Sprintf("activity row %d (%s): %s", i+1, fileFormat, reason))
			trackWarning = errors.New(reason)
		}
		if filename != "" {
			fileBytes, format, err = readStravaActivityFile(params.Source, filename)
			if err != nil {
				warnTrack(importutil.FileFormatFromName(filename), err)
			}
			storedName = stravaStoredName(filename)
		}

		var hashStr string
		if len(fileBytes) > 0 {
			hashStr = contentHash(fileBytes)
			tracker.SetFileHash(ctx, hashStr)
		}
		var shared []exportRow
		// settleReported finds all rows of the recording. If there are
		// several, the row names the sport of one part. It can add what the
		// recording lacks, but not correct all of it.
		settleReported := func(sessions ...*model.ActivityData) {
			shared = recordings.sharing(entry, hashStr, sessions...)
			if len(shared) == 1 {
				importMeta.PlatformSport = reported
			} else if reported != nil {
				reported.Corrects = false
			}
		}
		var plan recordingPlan
		if len(fileBytes) == 0 {
			settleReported()
		} else {
			// For FIT files, try multi-session parsing to handle multisport activities.
			var parsedData *model.ActivityData
			if format == "fit" {
				sessions, msParseErr := fitimport.ParseMultiSessionFIT(fileBytes, storedName)
				if errors.Is(msParseErr, fitimport.ErrInvalidMultisport) {
					tracker.Error(ctx, msParseErr)
					result.Fail(importutil.FailedFileUnreadable, filename, fmt.Sprintf("activity row %d (fit): %s", i+1, importutil.SafeErrorReason(msParseErr)))
					continue
				}
				if msParseErr == nil && len(sessions) == 1 {
					parsedData = sessions[0]
				}
				if msParseErr == nil && len(sessions) > 1 {
					for _, leg := range sessions {
						if leg.Source == "" {
							leg.Source = "Strava"
						}
					}
					// A row describes the whole recording unless several rows
					// share it. Then each row stands for one leg.
					settleReported(sessions...)
					// The parts name their own sports.
					importMeta.PlatformSport = nil
					if len(shared) == 1 {
						importMeta.RecordingTitle = activityName
						importMeta.RecordingDescription = description
						for _, leg := range sessions {
							leg.IsCommute = leg.IsCommute || isCommute
						}
					}
					// Stored only once the import is known to need the file.
					failure := importutil.FailedEntryNotSaved
					if params.ShadowFS != nil {
						importMeta.StoreOriginal = func(ctx context.Context) (string, error) {
							rec, err := params.ShadowFS.Put(ctx, shadowfs.FileEntry{
								UserID:      params.UserID,
								FileType:    "activity",
								ContentType: "application/octet-stream",
								FileName:    storedName,
								SizeBytes:   int64(len(fileBytes)),
								FileHash:    hashStr,
								Tags:        shadowfs.ActivitySchemaTags(importer.MultisportActivitySchemaTagsInput("fit", "strava", sessions)),
							}, bytes.NewReader(fileBytes))
							if err != nil {
								failure = importutil.FailedFileNotStored
								return "", err
							}
							return rec.ID, nil
						}
					}
					named := gearCandidates
					if recordedGear != "" {
						named = []string{recordedGear}
					}
					if len(named) > 0 {
						// Gear that fits no leg belongs to the recording as a whole.
						rest, open := importer.AssignRecordedGear(sessions, account.Select(named), recordedGear != "", canAsk)
						if recordedGear != "" {
							importMeta.ImportGearIDs = rest
						} else {
							importMeta.ImportGearCandidates = rest
						}
						gearOpen = open || (recordedGear == "" && len(rest) > 0 && !canAsk)
					}
					msResult, msErr := params.ImportService.ProcessMultisport(
						ctx, params.UserID, sessions, fileBytes, hashStr,
						"", "fit", storedName, importMeta,
					)
					if msErr != nil {
						reason := importutil.SafeErrorReason(msErr)
						slog.Warn("strava activities: ProcessMultisport failed", "module", "activities", "row", i+1, "format", "fit", "reason", importutil.LogReason(msErr))
						result.Fail(failure, label, fmt.Sprintf("activity row %d (fit): %s", i+1, reason))
						tracker.Error(ctx, errors.New(reason))
					} else if tracker.KeptEdits(msResult.EditsKept); msResult.Status == "skipped" {
						result.Skipped++
						tracker.Skipped(ctx, "duplicate", &msResult.ParentID)
					} else {
						if msResult.ParentCreated || msResult.Completed {
							result.Imported++
						} else {
							result.Skipped++ // counts as "not newly created" for import stats
						}
						tracker.Completed(ctx, msResult.ParentID)
					}
					if msErr == nil {
						importutil.AddEditsReview(&result.Review, labelOf(msResult.ParentID), msResult.EditsKept)
						importutil.AddGearReview(&result.Review, labelOf(msResult.ParentID), msResult.Status, gearOpen, msResult.Gear)
					}
					continue
				}

			}

			// Parse the file to fill GPS/stream data
			var parseErr error

			switch format {
			case "fit":
				if parsedData == nil {
					parsedData, parseErr = fitimport.ParseFIT(bytes.NewReader(fileBytes), storedName)
				}
			case "gpx":
				parsedData, parseErr = gpximport.ParseGPX(bytes.NewReader(fileBytes), storedName)
			case "tcx":
				parsedData, parseErr = tcximport.ParseTCX(bytes.NewReader(fileBytes), storedName)
			}

			if parseErr != nil {
				warnTrack(format, parseErr)
			}
			if parseErr != nil || parsedData == nil {
				settleReported()
			} else {
				settleReported(parsedData)
				plan = planRecording(entry, shared, parsedData)
				if plan.trim != nil {
					importMeta.Trim = plan.trim.window()
				}
				if plan.partial {
					data, otherMaxHR = ofRecording(data, parsedData, plan.trim), 0
				}
				mergeActivityData(data, parsedData)
				data.FileFormat = format
				reported.Apply(data)
				if reported != nil && reported.ContradictsRecording() {
					// Only now the coarse tag matters for the question.
					applyOffroadTag(sportType, &reported.Reported.SubType, tags)
				}
			}

			data.FileHash = hashStr
			data.FileFormat = format
		}

		// The coarsest and least reliable details fill what is still open.
		if data.MaxHeartRate == 0 {
			data.MaxHeartRate = otherMaxHR
		}
		applyOffroadTag(data.SportType, &data.SubType, tags)

		// File upload is deferred until after ProcessActivity confirms a "created" status.
		// This prevents orphaned files in ShadowFS for duplicates/skipped activities.
		var fileID string

		var csvSourceFile *stravaCSVSourceFile
		if len(fileBytes) == 0 {
			var csvErr error
			csvSourceFile, csvErr = buildStravaCSVSourceFile(params.UserID, stravaID, data, activityName, row, hdr)
			if csvErr != nil {
				slog.Warn("strava activities: build CSV-only source file failed", "row", i+1, "reason", importutil.LogReason(csvErr))
			} else {
				hashStr = csvSourceFile.hash
				format = importutil.SidecarFormatStravaCSV
				storedName = csvSourceFile.entry.FileName
				data.FileHash = hashStr
				data.FileFormat = format
			}
		}

		// Normalize the internal sidecar name for diagnostics.
		sourceFormat := format
		if sourceFormat == importutil.SidecarFormatStravaCSV || sourceFormat == "" {
			sourceFormat = "csv"
		}

		// --- ImportService pipeline ---
		if recordedGear != "" {
			data.ImportGearIDs = []string{recordedGear}
		}
		importer.ProposeRecordedGear(data, gearCandidates...)
		data.OriginalName = storedName
		actResult, err := params.ImportService.ProcessActivity(ctx, params.UserID, data, fileBytes, importMeta)
		if err != nil {
			slog.Warn("strava activities: ProcessActivity failed", "row", i+1, "reason", importutil.LogReason(err))
			result.Fail(importutil.FailedEntryNotSaved, label, fmt.Sprintf("activity row %d (%s): %s", i+1, sourceFormat, importutil.SafeErrorReason(err)))
			tracker.Error(ctx, err)
			continue
		}

		// A track that could not be read is a failure of its own and was not left out.
		editsKept := actResult.EditsKept && trackWarning == nil
		tracker.KeptEdits(editsKept)
		importutil.AddEditsReview(&result.Review, labelOf(actResult.ActivityID), editsKept)
		// Told once: a repeated import finds the recording as the user left it.
		if ownRow := !ofOtherRow(actResult.Stored, entry); !actResult.StartedOrResumed() {
			tracker.SharedRecording(len(shared) > 1 && !ownRow)
		} else if ownRow {
			trackWarning = cmp.Or(trackWarning, plan.tell(ctx, params, result, entry, shared))
		}
		reviewGear := func() {
			importutil.AddGearReview(&result.Review, labelOf(actResult.ActivityID), actResult.Status, gearOpen, data.ImportGearOutcome)
		}
		if actResult.Status == "skipped" {
			result.Skipped++
			tracker.Skipped(ctx, "duplicate", &actResult.ActivityID)
			reviewGear()
			continue
		}
		if !actResult.ResumeStorage && actResult.Status != "created" && actResult.ShouldPostProcess() {
			postErr := params.ImportService.PostProcess(ctx, params.UserID, actResult.ActivityID, data, fileID, format, storedName, actResult.Origin())
			reviewGear()
			if postErr != nil {
				tracker.Error(ctx, postErr)
				result.Fail(importutil.FailedProcessing, label, fmt.Sprintf("activity row %d (%s): %s", i+1, sourceFormat, importutil.SafeErrorReason(postErr)))
				continue
			}
			result.Skipped++ // counts as "not newly created" for import stats
			tracker.CompletedWithWarning(ctx, actResult.ActivityID, trackWarning)
			continue
		}
		if !actResult.ResumeStorage && (actResult.Status == "enriched" || actResult.Status == "replaced") {
			reviewGear()
			result.Skipped++ // counts as "not newly created" for import stats
			tracker.CompletedWithWarning(ctx, actResult.ActivityID, trackWarning)
			continue
		}

		// New activity inserted — upload original file via ShadowFS.
		// A retry after a failed original upload also needs to store the file.
		if len(fileBytes) > 0 {
			contentType := "application/octet-stream"
			if format == "gpx" || format == "tcx" {
				contentType = "application/xml"
			}
			if params.ShadowFS != nil {
				rec, putErr := params.ShadowFS.Put(ctx, shadowfs.FileEntry{
					UserID:      params.UserID,
					FileType:    "activity",
					ContentType: contentType,
					FileName:    storedName,
					SizeBytes:   int64(len(fileBytes)),
					FileHash:    hashStr,
					Tags:        shadowfs.ActivitySchemaTags(importer.ActivitySchemaTagsInputFromData(format, "strava", data)),
				}, bytes.NewReader(fileBytes))
				if putErr != nil {
					tracker.Error(ctx, putErr)
					result.Fail(importutil.FailedFileNotStored, label, fmt.Sprintf("activity row %d (%s): %s", i+1, sourceFormat, importutil.SafeErrorReason(putErr)))
					continue
				} else {
					fileID = rec.ID
				}
			}
		} else if csvSourceFile != nil && params.ShadowFS != nil {
			rec, putErr := putStravaCSVSourceFile(ctx, params.ShadowFS, csvSourceFile)
			if putErr != nil {
				tracker.Error(ctx, putErr)
				result.Fail(importutil.FailedFileNotStored, label, fmt.Sprintf("activity row %d (%s): %s", i+1, sourceFormat, importutil.SafeErrorReason(putErr)))
				continue
			} else {
				fileID = rec.ID
			}
		}

		// New activity inserted: run PostProcess (streams, track, heatmap, Stage 1, NATS…)
		err = params.ImportService.PostProcess(ctx, params.UserID, actResult.ActivityID, data, fileID, format, storedName, actResult.Origin())
		reviewGear()
		if err != nil {
			tracker.Error(ctx, err)
			result.Fail(importutil.FailedProcessing, label, fmt.Sprintf("activity row %d (%s): %s", i+1, sourceFormat, importutil.SafeErrorReason(err)))
			continue
		}
		tracker.CompletedWithWarning(ctx, actResult.ActivityID, trackWarning)

		result.Imported++
	}

	slog.Info("strava activities import done",
		"imported", result.Imported,
		"skipped", result.Skipped,
		"errors", len(result.Errors),
	)
	return result, nil
}

// ofOtherRow reports whether the stored activity is known as another one of the
// service.
func ofOtherRow(stored *model.Activity, row exportRow) bool {
	return stored != nil && stored.StravaActivityID != nil && *stored.StravaActivityID != row.id
}

// stravaMaxHeartRates returns the value of the second of the repeated columns
// and that of the last other column with one. Either is 0 when missing.
func stravaMaxHeartRates(row []string, cols []int) (preferred, other int) {
	for i, col := range cols {
		hr, _ := parseInt(colVal(row, col))
		if i == min(1, len(cols)-1) {
			preferred = max(0, hr)
		} else if hr > 0 {
			other = hr
		}
	}
	return preferred, other
}

// stravaTags returns the lower-case tokens of the "Tag" column, such as
// "riding|commute". Older exports do not have the column.
func stravaTags(row []string, hdr map[string]int) []string {
	tags := strings.Split(strings.ToLower(hdrVal(row, hdr, "Tag")), "|")
	for i := range tags {
		tags[i] = strings.TrimSpace(tags[i])
	}
	return tags
}

// isStravaCommute reads the flag from every commute column. Exports have two
// of them, and which one is filled depends on the age of the export.
func isStravaCommute(row []string, cols []int, tags []string) bool {
	return slices.Contains(tags, "commute") || slices.ContainsFunc(cols, func(col int) bool {
		commute, _ := parseBool(colVal(row, col))
		return commute
	})
}

// stravaActivityGearNames returns the distinct values of all gear columns.
// An export can hold two of them, one with the name and one with a number
// that no gear is called, so the first filled column is not enough.
func stravaActivityGearNames(row []string, hdr map[string]int) []string {
	var names []string
	for _, col := range []string{"Aktivitätsausrüstung", "Activity Gear", "Ausrüstung", "Gear"} {
		if value := hdrVal(row, hdr, col); value != "" && !slices.Contains(names, value) {
			names = append(names, value)
		}
	}
	return names
}

// stravaGearNumbers returns the names each gear number stands for. Some rows
// hold only the number, others the number together with the name.
func stravaGearNumbers(rows [][]string, hdr map[string]int) map[string][]string {
	numbers := map[string][]string{}
	for _, row := range rows {
		values := stravaActivityGearNames(row, hdr)
		if len(values) != 2 {
			continue
		}
		for i, number := range values {
			name := values[1-i]
			if isGearNumber(number) && !isGearNumber(name) && !slices.Contains(numbers[number], name) {
				numbers[number] = append(numbers[number], name)
			}
		}
	}
	return numbers
}

func isGearNumber(value string) bool {
	return strings.Trim(value, "0123456789.") == ""
}

// resolveStravaActivityGear returns the one gear the names refer to. Names
// without gear do not count. If the names leave several gears open or refer to
// different ones, it returns these as candidates instead. named looks up all
// gear a name can stand for.
func resolveStravaActivityGear(names []string, named func(name string) (namedGear, error)) (gearID string, candidates []string, err error) {
	var all, common []string
	certain := false
	for _, name := range names {
		gear, err := named(name)
		if err != nil {
			return "", nil, err
		}
		ids := gear.ids
		if len(ids) == 0 {
			continue
		}
		certain = certain || !gear.open
		if all == nil {
			common = ids
		} else {
			common = slices.DeleteFunc(slices.Clone(common), func(id string) bool { return !slices.Contains(ids, id) })
		}
		for _, id := range ids {
			if !slices.Contains(all, id) {
				all = append(all, id)
			}
		}
	}
	if len(common) == 0 {
		return "", all, nil
	}
	if len(common) == 1 && certain {
		return common[0], nil, nil
	}
	return "", common, nil
}

func csvRowToMap(row []string, hdr map[string]int) map[string]string {
	m := make(map[string]string, len(hdr))
	for key, idx := range hdr {
		if idx < len(row) && row[idx] != "" {
			m[key] = row[idx]
		}
	}
	return m
}

type stravaCSVSourceFile struct {
	entry shadowfs.FileEntry
	data  []byte
	hash  string // Stable activity import identity, independent of stored JSON bytes.
}

func buildStravaCSVSourceFile(userID string, stravaID int64, data *model.ActivityData, activityName string, row []string, hdr map[string]int) (*stravaCSVSourceFile, error) {
	csvJSON := &sidecar.ManualActivityFile{
		SchemaVersion:  1,
		FileFormat:     importutil.SidecarFormatStravaCSV,
		SportType:      data.SportType,
		SubType:        data.SubType,
		Title:          activityName,
		StartedAt:      data.StartedAt,
		ElapsedTimeS:   float64(data.ElapsedTimeS),
		MovingTimeS:    float64(data.MovingTimeS),
		DistanceM:      data.DistanceM,
		ElevationGainM: data.ElevationGainM,
		ElevationLossM: data.ElevationLossM,
		AvgSpeedMS:     data.AvgSpeedMS,
		MaxSpeedMS:     data.MaxSpeedMS,
		MaxElevationM:  data.MaxElevationM,
		MinElevationM:  data.MinElevationM,
		AvgHeartRate:   data.AvgHeartRate,
		MaxHeartRate:   data.MaxHeartRate,
		AvgCadence:     data.AvgCadence,
		TotalCalories:  data.TotalCalories,
		AvgTempC:       data.AvgTemperatureC,
		IsElectric:     data.IsElectric,
		IsIndoor:       data.IsIndoor,
		IsVirtual:      data.IsVirtual,
		IsCommute:      data.IsCommute,
		Source:         "Strava",
		SourceFields:   csvRowToMap(row, hdr),
		CreatedAt:      data.StartedAt.UTC(),
	}
	detHash := sha256.Sum256(fmt.Appendf(nil, "strava_csv|%d|%s", stravaID, data.StartedAt.Format(time.RFC3339)))
	hashStr := hex.EncodeToString(detHash[:])
	jsonBytes, err := csvJSON.Marshal()
	if err != nil {
		return nil, err
	}
	jsonHash := contentHash(jsonBytes)
	return &stravaCSVSourceFile{
		data: jsonBytes,
		hash: hashStr,
		entry: shadowfs.FileEntry{
			UserID:      userID,
			FileType:    "activity",
			ContentType: "application/json",
			FileName:    fmt.Sprintf("strava_%d.json", stravaID),
			SizeBytes:   int64(len(jsonBytes)),
			FileHash:    jsonHash,
			Tags: shadowfs.ActivitySchemaTags(func() shadowfs.ActivitySchemaTagsInput {
				input := importer.ActivitySchemaTagsInputFromData(importutil.SidecarFormatStravaCSV, "strava", data)
				input.Title = activityName
				return input
			}()),
		},
	}, nil
}

func putStravaCSVSourceFile(ctx context.Context, fs shadowfs.ShadowFS, file *stravaCSVSourceFile) (shadowfs.FileRecord, error) {
	return fs.Put(ctx, file.entry, bytes.NewReader(file.data))
}

// stravaStoredName names the decompressed recording, without the directory of
// the export.
func stravaStoredName(relPath string) string {
	name := filepath.Base(relPath)
	if ext := filepath.Ext(name); strings.EqualFold(ext, ".gz") {
		name = strings.TrimSuffix(name, ext)
	}
	return name
}

// readStravaActivityFile reads and optionally decompresses an activity file.
// Supported: .fit, .gpx, .fit.gz, .gpx.gz, .tcx, .tcx.gz
func readStravaActivityFile(src ExportSource, relPath string) ([]byte, string, error) {
	raw, err := src.ReadFile(relPath)
	if err != nil {
		return nil, "", err
	}

	// Decompress gzip if needed
	lower := strings.ToLower(relPath)
	if strings.HasSuffix(lower, ".gz") {
		gr, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			return nil, "", fmt.Errorf("gzip open: %w", err)
		}
		defer gr.Close()
		// L44: Error on truncation by reading one byte beyond the limit.
		decompressed, readErr := io.ReadAll(io.LimitReader(gr, maxStravaFileSize+1))
		if readErr != nil {
			return nil, "", fmt.Errorf("gzip read: %w", readErr)
		}
		if int64(len(decompressed)) > maxStravaFileSize {
			return nil, "", errors.New("file too large")
		}
		raw = decompressed
		// Strip .gz suffix for format detection
		lower = strings.TrimSuffix(lower, ".gz")
	}

	if len(raw) == 0 {
		return nil, "", io.ErrUnexpectedEOF
	}
	format := importutil.DetectFormat(raw, lower)
	if format == "" {
		return nil, "", errors.New("unsupported format")
	}
	return raw, format, nil
}

// The CSV elapsed column includes pauses. Only a recording can distinguish
// a running timer at rest from a stopped one.
func applyCSVTimes(data *model.ActivityData, row []string, hdr map[string]int) {
	if elapsed, ok := parseGermanInt(hdrVal(row, hdr, "Verstrichene Zeit")); ok {
		data.ElapsedTimeS = max(0, elapsed)
	}
	if moving, _ := parseGermanInt(hdrVal(row, hdr, "Bewegungszeit")); moving > 0 {
		data.MovingTimeS = moving
		data.TotalsOrigins.MovingTime = model.OriginPlatform
	}
	activityutil.ApplySummaryTimes(data)
}

// reportedValues returns what the row says about the activity, before the values
// of its file are added. The row describes the activity as it is shown there,
// which can be a part of the recording.
func reportedValues(data *model.ActivityData, otherMaxHR int) *model.ReportedValues {
	return &model.ReportedValues{
		StartedAt: data.StartedAt, ElapsedTimeS: data.ElapsedTimeS,
		AvgHeartRate: data.AvgHeartRate, MaxHeartRate: cmp.Or(data.MaxHeartRate, otherMaxHR),
		AvgCadence: data.AvgCadence, AvgTemperatureC: data.AvgTemperatureC,
		MaxElevationM: data.MaxElevationM, MinElevationM: data.MinElevationM,
		TotalCalories: data.TotalCalories, TSS: data.TSS,
	}
}

// mergeActivityData merges parsedData (GPS/stream data) into base (CSV metadata).
// GPS and stream fields from parsed file take precedence; CSV metrics fill gaps.
func mergeActivityData(base, parsed *model.ActivityData) {
	// Always use GPS/stream/track data from parsed file
	base.HasGPS = parsed.HasGPS
	base.StartLat = parsed.StartLat
	base.StartLng = parsed.StartLng
	base.EndLat = parsed.EndLat
	base.EndLng = parsed.EndLng
	base.Streams = parsed.Streams
	base.Events = parsed.Events
	base.TrackPoints = parsed.TrackPoints
	base.Sensors = parsed.Sensors
	base.Laps = parsed.Laps
	base.Splits = parsed.Splits
	base.SplitSummaries = parsed.SplitSummaries
	base.Lengths = parsed.Lengths
	base.ClimbProEvents = parsed.ClimbProEvents
	base.TimeInZoneData = parsed.TimeInZoneData

	// The clock of the device gives the local time of a recording without GPS.
	base.LocalTimestamp, base.LocalTimestampUTC = parsed.LocalTimestamp, parsed.LocalTimestampUTC
	base.DeviceTzOffsetQuarters = parsed.DeviceTzOffsetQuarters

	// Use a complete file window together with its timer, including a
	// genuine zero. Reprocessing the stored track must yield the same times.
	if parsed.ElapsedTimeS > 0 {
		if !parsed.StartedAt.IsZero() {
			base.StartedAt = parsed.StartedAt
		}
		base.ElapsedTimeS = parsed.ElapsedTimeS
		base.TimerTimeS = parsed.TimerTimeS
		base.DeviceMovingTimeS = parsed.DeviceMovingTimeS
		base.ExportedMovingTimeS = parsed.ExportedMovingTimeS
		base.EndedAt = parsed.EndedAt
		if base.EndedAt.IsZero() {
			base.EndedAt = base.StartedAt.Add(time.Duration(base.ElapsedTimeS) * time.Second)
		}
	}

	// Fill gaps in metrics from parsed data.
	if parsed.MovingTimeS > 0 || parsed.ExportedMovingTimeS != nil || parsed.TimerTimeS != nil || len(parsed.Streams) >= 2 {
		base.MovingTimeS = parsed.MovingTimeS
		base.TotalsOrigins.MovingTime = parsed.TotalsOrigins.MovingTime
	}
	if base.ElapsedTimeS > 0 {
		base.MovingTimeS = min(base.ElapsedTimeS, base.MovingTimeS)
	}
	if base.DistanceM == 0 && parsed.DistanceM != 0 {
		base.DistanceM = parsed.DistanceM
		base.TotalsOrigins.Distance = parsed.TotalsOrigins.Distance
	}
	if base.ElevationGainM == 0 && parsed.ElevationGainM != 0 {
		base.ElevationGainM = parsed.ElevationGainM
		base.TotalsOrigins.Elevation = parsed.TotalsOrigins.Elevation
	}
	if base.AvgHeartRate == 0 && parsed.AvgHeartRate != 0 {
		base.AvgHeartRate = parsed.AvgHeartRate
	}
	if base.MaxHeartRate == 0 && parsed.MaxHeartRate != 0 {
		base.MaxHeartRate = parsed.MaxHeartRate
	}
	if base.AvgPowerW == 0 && parsed.AvgPowerW != 0 {
		base.AvgPowerW = parsed.AvgPowerW
	}
	if base.MaxPowerW == 0 && parsed.MaxPowerW != 0 {
		base.MaxPowerW = parsed.MaxPowerW
	}
	if base.NormalizedPowerW == 0 && parsed.NormalizedPowerW != 0 {
		base.NormalizedPowerW = parsed.NormalizedPowerW
	}

	// The recorded sport replaces the one of the row, which is reconciled with
	// it afterwards. See importer.PlatformSport.
	base.FitSportID = parsed.FitSportID
	base.FitSubSportID = parsed.FitSubSportID
	if !sport.IsUnspecified(parsed.SportType) {
		base.SportType, base.SubType = parsed.SportType, parsed.SubType
		base.IsElectric, base.IsIndoor, base.IsVirtual = parsed.IsElectric, parsed.IsIndoor, parsed.IsVirtual
	} else {
		// Taken over by the reconciliation, which then adjusts the moving time.
		if base.SportType != "multisport" {
			base.SportType, base.SubType = "unknown", ""
		}
		base.IsElectric = base.IsElectric || parsed.IsElectric
		base.IsIndoor = base.IsIndoor || parsed.IsIndoor
		base.IsVirtual = base.IsVirtual || parsed.IsVirtual
	}
	if parsed.IsCommute {
		base.IsCommute = true
	}
}

// parseStravaDateTime parses Strava date strings in German ("DD.MM.YYYY, HH:MM:SS")
// or English ("Jan 1, 2025, 3:30:55 PM") format into a time.Time (UTC).
func parseStravaDateTime(s string) (time.Time, error) {
	s = strings.TrimSpace(s)

	// English format: "Jan 1, 2025, 3:30:55 PM" or "Jan 4, 2025, 2:00:00 PM"
	if t, err := time.Parse("Jan 2, 2006, 3:04:05 PM", s); err == nil {
		return t, nil
	}
	// English 24h variants (some locales), month or day first
	if t, err := time.Parse("Jan 2, 2006, 15:04:05", s); err == nil {
		return t, nil
	}
	if t, err := time.Parse("2 Jan 2006, 15:04:05", s); err == nil {
		return t, nil
	}

	// German format: "13.08.2019, 09:54:21"
	if t, err := time.Parse("02.01.2006, 15:04:05", s); err == nil {
		return t, nil
	}
	// German without comma
	if t, err := time.Parse("02.01.2006 15:04:05", s); err == nil {
		return t, nil
	}

	return time.Time{}, errors.New("invalid date format")
}

type normalizedStravaSport struct {
	SportType  string
	SubType    string
	IsElectric bool
	IsIndoor   bool
	IsVirtual  bool
}

// applyElectricTag adds the motor an activity type such as "Ride" leaves out.
func (s *normalizedStravaSport) applyElectricTag(tags []string) {
	if !slices.Contains(tags, "e_riding") {
		return
	}
	if sport.IsUnspecified(s.SportType) {
		s.SportType, s.SubType = "cycling", ""
	}
	s.IsElectric = s.IsElectric || s.SportType == "cycling"
}

// reportedSport returns the sport the row of an activity names, nil if that is
// no specific one. It wins over the recording: unlike the profile chosen on
// the device, the user can correct it afterwards.
func reportedSport(row *model.ActivityData) *importer.PlatformSport {
	reported := importer.SportSnapshotOf(row)
	if !reported.IsSpecific() {
		return nil
	}
	return &importer.PlatformSport{
		Source: "strava", Reported: reported, Corrects: true, SummaryFormat: importutil.SidecarFormatStravaCSV,
	}
}

// applyOffroadTag makes a ride a mountain bike ride when neither its activity
// type nor its recording names a kind of cycling.
func applyOffroadTag(sportType string, subType *string, tags []string) {
	if sportType == "cycling" && sport.CanonicalSubTypeID(*subType) == "" && slices.Contains(tags, "offroad") &&
		(slices.Contains(tags, "riding") || slices.Contains(tags, "e_riding")) {
		*subType = "mountain"
	}
}

func normalizeStravaSportFields(stravaSport string, row ...int) (normalizedStravaSport, error) {
	return normalizeStravaSportFieldsWithRecorder(stravaSport, importmetrics.RecordUnmappedSport, row...)
}

func normalizeStravaSportFieldsWithRecorder(stravaSport string, recordUnmappedSport func(importmetrics.Source), row ...int) (normalizedStravaSport, error) {
	resolved, err := sport.ResolveSport(sport.ResolveInput{Source: sport.SourceStrava, RawSport: stravaSport})
	if err != nil {
		return normalizedStravaSport{}, err
	}
	if !resolved.Resolved {
		attrs := []any{"source", "strava"}
		if len(row) != 0 {
			attrs = append(attrs, "row", row[0])
		}
		slog.Warn("strava: unmapped sport type", attrs...)
		recordUnmappedSport(importmetrics.SourceStrava)
		return normalizedStravaSport{SportType: "unknown"}, nil
	}
	modifiers := sport.ApplyModifierPatch(sport.ModifierValues{}, resolved.Patch)
	out := normalizedStravaSport{
		SportType:  resolved.Tuple.SportType,
		SubType:    resolved.Tuple.SubType,
		IsElectric: modifiers.IsElectric,
		IsIndoor:   modifiers.IsIndoor,
		IsVirtual:  modifiers.IsVirtual,
	}
	return out, nil
}
