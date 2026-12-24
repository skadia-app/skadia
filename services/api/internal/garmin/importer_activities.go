package garmin

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

// ActivitiesImporter imports FIT/GPX/TCX files from Garmin UploadedFiles ZIPs.
//
// Real Garmin export structure:
//
//	DI_CONNECT/DI-Connect-Uploaded-Files/UploadedFiles_0-_Part1.zip
//	  → files named: <email>_<uploadFileId>_<originalFilename>.<ext>
//	    e.g. user@example.com_100000000001_1000000001.gpx
//
// The middle segment identifies the upload, not the Garmin Connect activity.
// The summaries link recordings to activity IDs, see loadActivitySummaryIndex.
// CSV files (weight logs etc.) are skipped.
type ActivitiesImporter struct{}

func (a *ActivitiesImporter) Name() string { return "activities" }
func (a *ActivitiesImporter) Description() string {
	return "Aktivitäten (FIT/GPX/TCX aus UploadedFiles)"
}
func (a *ActivitiesImporter) Priority() int { return 30 }

func (a *ActivitiesImporter) Detect(src ExportSource) (bool, int, error) {
	zips, err := src.FindFiles("DI_CONNECT/DI-Connect-Uploaded-Files/UploadedFiles_*.zip")
	if err != nil || len(zips) == 0 {
		return false, 0, err
	}
	count := 0
	unreadable := false
	for _, z := range zips {
		zr, err := OpenExportZIP(src, z)
		if err != nil {
			unreadable = true
			continue
		}
		for index := range zr.File {
			if _, ok := zr.activityCandidate(index); ok {
				count++
			}
		}
		zr.Close()
	}
	return count > 0 || unreadable, count, nil
}

// activityCandidate applies the same cached FIT probe to scan and import.
func (zr *ExportZIP) activityCandidate(index int) (*fitProbe, bool) {
	f := zr.File[index]
	if !strings.HasSuffix(strings.ToLower(f.Name), ".fit") {
		return nil, isActivityFile(f.Name)
	}
	p := zr.probe(index)
	kind, err := p.classify(nil)
	return p, err != nil || kind == fitFileTypeActivity
}

// TODO(visibility): Extend loadActivitySummaryIndex to also extract the "rule" field ("private"/"public")
// per activity and map it to data.Visibility during import.

func (a *ActivitiesImporter) Import(ctx context.Context, params ImportParams) (*ImportResult, error) {
	result := &ImportResult{}

	zips, err := params.Source.FindFiles("DI_CONNECT/DI-Connect-Uploaded-Files/UploadedFiles_*.zip")
	if err != nil || len(zips) == 0 {
		slog.Warn("garmin activities: no uploaded files ZIPs found")
		return result, err
	}

	allFiles, err := collectActivityFiles(ctx, params.Source, zips, result)
	if err != nil {
		return result, err
	}
	total := len(allFiles)

	if err := ctx.Err(); err != nil {
		return result, err
	}
	slog.Info("garmin activities: found activity files", "count", total)

	// Build a map from start time → real Garmin Connect activity ID (plus child
	// legs keyed by parent ID so multisport leg gear can be resolved too).
	// UploadedFiles filenames contain upload file IDs, not the activity IDs shown
	// in Garmin Connect URLs — the summarizedActivities JSON has the real IDs.
	summaries := loadActivitySummaryIndex(params.Source, result)
	recorded, err := loadRecordedGear(ctx, params, summaries, result)
	if err != nil {
		slog.Warn("garmin activities: cannot load gear", "reason", importutil.LogReason(err))
		return result, fmt.Errorf("load activity gear: %w", err)
	}

	reader := activityArchiveReader{source: params.Source}
	defer reader.close()
	links := garminActivityLinks{summaries: summaries.byStartTime, candidates: map[int64]garminRecordingCandidates{}, claims: map[int64]string{}}
	// Inventory every decodable file, including those outside the selected
	// date range. An excluded exact recording is still evidence that a
	// nearby file must not borrow its summary. Retain only hashes/classes.
	for i := range allFiles {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		raw, err := reader.read(allFiles[i])
		if err != nil {
			continue // The normal import pass records this file's error.
		}
		sessions, _, err := parseGarminActivityFile(raw, allFiles[i].fileName, allFiles[i].probe)
		if err != nil || len(sessions) == 0 {
			continue
		}
		allFiles[i].approximate = links.observe(sessions[0].StartedAt, recordingHash(raw))
	}
	// Exact and unrelated files retain their order, followed by approximate
	// candidates in their original order. Each file is decoded twice, not
	// again just to decide ordering; at most one ZIP reader stays open.
	slices.SortStableFunc(allFiles, func(a, b activityFileRef) int {
		if a.approximate == b.approximate {
			return 0
		}
		if a.approximate {
			return 1
		}
		return -1
	})
	current := 0
	for _, ref := range allFiles {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		current++
		if params.OnProgress != nil {
			params.OnProgress(current, total, fmt.Sprintf("activities: %d/%d", current, total))
		}
		fileFmt := importutil.FileFormatFromName(ref.fileName)

		var batchIDPtr *string
		if params.JobID != "" {
			batchIDPtr = &params.JobID
		}
		tracker := params.DB.NewImportTracker(ctx, params.UserID, "garmin", "", nil, batchIDPtr, model.ImportTypeActivity)
		tracker.Processing(ctx)

		fileBytes, err := reader.read(ref)
		if err != nil {
			reason := importutil.SafeErrorReason(err)
			slog.Warn("garmin activities: cannot read entry from zip", "module", "activities", "index", current, "format", fileFmt, "reason", importutil.LogReason(err))
			result.Fail(importutil.FailedFileUnreadable, ref.fileName, fmt.Sprintf("activity %d (%s): %s", current, fileFmt, reason))
			tracker.Error(ctx, errors.New(reason))
			continue
		}

		sessions, format, err := parseGarminActivityFile(fileBytes, ref.fileName, ref.probe)
		if err != nil {
			reason := importutil.SafeErrorReason(err)
			tracker.Error(ctx, errors.New(reason))
			result.Fail(importutil.FailedFileUnreadable, ref.fileName, fmt.Sprintf("activity %d (%s): %s", current, fileFmt, reason))
			continue
		}
		if len(sessions) == 0 {
			result.Skipped++
			tracker.Skipped(ctx, "format_unsupported", nil)
			continue
		}
		data := sessions[0]
		if format == "fit" && params.ImportService != nil {
			if len(sessions) > 1 {
				// Date filter before identity claims or storing the original.
				if !params.Options.InDateRange(sessions[0].StartedAt) {
					result.Skipped++
					tracker.Skipped(ctx, "date_filtered", nil)
					continue
				}

				parentGarminID, identityErr := links.resolve(ctx, params, fileBytes, sessions)
				if identityErr != nil {
					tracker.Error(ctx, identityErr)
					result.Fail(importutil.FailedEntryNotSaved, ref.fileName, fmt.Sprintf("activity %d (%s): %s", current, format, importutil.SafeErrorReason(identityErr)))
					continue
				}

				for _, leg := range sessions {
					if leg.Source == "" {
						leg.Source = "Garmin"
					}
				}

				// Multisport detected — route through ProcessMultisport.
				hashArr := sha256.Sum256(fileBytes)
				hashStr := hex.EncodeToString(hashArr[:])
				tracker.SetFileHash(ctx, hashStr)

				meta := importer.ImportMetadata{
					SourcePlatform:        "garmin",
					ConflictStrategy:      params.Options.ConflictStrategy,
					PreserveExistingSport: true,
				}
				meta.GarminActivityID = parentGarminID
				legIDs := matchGarminLegs(summaries.childrenByParent[parentGarminID], sessions)
				meta.Legs = make([]importer.RecordingLeg, len(sessions))
				for i, leg := range sessions {
					meta.Legs[i].PlatformSport = reportedSport(summaries.activityType[legIDs[i]])
					meta.Legs[i].PlatformSport.Apply(leg)
				}
				gearOpen, gearErr := recorded.assignRecording(ctx, &meta, legIDs, sessions)
				if gearErr != nil {
					reason := importutil.SafeErrorReason(gearErr)
					result.Fail(importutil.FailedEntryNotSaved, ref.fileName, fmt.Sprintf("activity %d (%s): %s", current, format, reason))
					tracker.Error(ctx, errors.New(reason))
					continue
				}

				// Defer ShadowFS.Put until ProcessMultisport confirms the original
				// must actually be persisted (skipping duplicates without writing).
				failure := importutil.FailedEntryNotSaved
				if params.ShadowFS != nil {
					safeName := filepath.Base(ref.fileName) // L47: sanitize
					tags := shadowfs.ActivitySchemaTags(importer.MultisportActivitySchemaTagsInput("fit", "garmin", sessions))
					meta.StoreOriginal = func(putCtx context.Context) (string, error) {
						rec, putErr := params.ShadowFS.Put(putCtx, shadowfs.FileEntry{
							UserID:      params.UserID,
							FileType:    "activity",
							ContentType: "application/octet-stream",
							FileName:    safeName,
							SizeBytes:   int64(len(fileBytes)),
							FileHash:    hashStr,
							Tags:        tags,
						}, bytes.NewReader(fileBytes))
						if putErr != nil {
							failure = importutil.FailedFileNotStored
							return "", putErr
						}
						return rec.ID, nil
					}
				}

				msResult, msErr := params.ImportService.ProcessMultisport(ctx, params.UserID, sessions, fileBytes, hashStr, "", "fit", ref.fileName, meta)
				if msErr != nil {
					reason := importutil.SafeErrorReason(msErr)
					slog.Warn("garmin activities: multisport import failed", "module", "activities", "index", current, "format", format, "sessions", len(sessions), "reason", importutil.LogReason(msErr))
					result.Fail(failure, ref.fileName, fmt.Sprintf("activity %d (%s): %s", current, format, reason))
					tracker.Error(ctx, errors.New(reason))
					continue
				}
				links.claim(parentGarminID, msResult.ParentID)
				day := importutil.ActivityDay(ctx, params.DB, params.UserID, msResult.ParentID, sessions[0].StartedAt)
				tracker.KeptEdits(msResult.EditsKept)
				importutil.AddEditsReview(&result.Review, day, msResult.EditsKept)
				importutil.AddGearReview(&result.Review, day, msResult.Status, gearOpen, msResult.Gear)
				if msResult.Status == "skipped" {
					result.Skipped++
					tracker.Skipped(ctx, "duplicate", &msResult.ParentID)
				} else {
					for _, child := range msResult.Children {
						if child.Status == "created" {
							result.Imported++
						} else {
							result.Skipped++
						}
					}
					slog.Info("garmin activities: multisport imported", "sessions", len(sessions))
					tracker.Completed(ctx, msResult.ParentID)
				}
				continue
			}

		}

		// Date filter
		if !params.Options.InDateRange(data.StartedAt) {
			result.Skipped++
			tracker.Skipped(ctx, "date_filtered", nil)
			continue
		}

		garminID, identityErr := links.resolve(ctx, params, fileBytes, sessions)
		if identityErr != nil {
			tracker.Error(ctx, identityErr)
			result.Fail(importutil.FailedEntryNotSaved, ref.fileName, fmt.Sprintf("activity %d (%s): %s", current, format, importutil.SafeErrorReason(identityErr)))
			continue
		}

		if data.Source == "" {
			data.Source = "Garmin"
		}

		// Compute file hash and set it on data before ProcessActivity (mirrors upload handler)
		hashArr := sha256.Sum256(fileBytes)
		hashStr := hex.EncodeToString(hashArr[:])
		data.FileHash = hashStr
		tracker.SetFileHash(ctx, hashStr)

		meta := importer.ImportMetadata{
			SourcePlatform:        "garmin",
			ConflictStrategy:      params.Options.ConflictStrategy,
			PreserveExistingSport: true,
		}
		meta.GarminActivityID = garminID
		meta.PlatformSport = reportedSport(summaries.activityType[garminID])
		meta.PlatformSport.Apply(data)
		gearOpen := recorded.assignActivity(data, garminID)
		actResult, processErr := params.ImportService.ProcessActivity(ctx, params.UserID, data, fileBytes, meta)
		if processErr != nil {
			reason := importutil.SafeErrorReason(processErr)
			slog.Error("garmin activities: ProcessActivity failed", "module", "activities", "index", current, "format", format, "reason", importutil.LogReason(processErr))
			result.Fail(importutil.FailedEntryNotSaved, ref.fileName, fmt.Sprintf("activity %d (%s): %s", current, format, reason))
			tracker.Error(ctx, errors.New(reason))
			continue
		}

		// A single-file duplicate can be an existing multisport discipline,
		// recording container or fusion result. The importer leaves those
		// unchanged; do not attach a new summary later.
		if !actResult.ProtectedRecording {
			links.claim(garminID, actResult.ActivityID)
		}

		day := importutil.ActivityDay(ctx, params.DB, params.UserID, actResult.ActivityID, data.StartedAt)
		tracker.KeptEdits(actResult.EditsKept)
		importutil.AddEditsReview(&result.Review, day, actResult.EditsKept)
		reviewGear := func() {
			importutil.AddGearReview(&result.Review, day, actResult.Status, gearOpen, data.ImportGearOutcome)
		}
		if actResult.Status == "skipped" {
			reviewGear()
			result.Skipped++
			tracker.Skipped(ctx, "duplicate", &actResult.ActivityID)
			continue
		}

		// Store an original on creation or after an earlier link failure.
		// For enriched/replaced the file already exists in storage — uploading again creates
		// duplicate ShadowFS records (M20).
		if !actResult.ResumeStorage && actResult.Status != "created" {
			if actResult.ShouldPostProcess() {
				postErr := params.ImportService.PostProcess(ctx, params.UserID, actResult.ActivityID, data, "", format, ref.fileName, actResult.Origin())
				if postErr != nil {
					reviewGear()
					tracker.Error(ctx, postErr)
					result.Fail(importutil.FailedProcessing, ref.fileName, fmt.Sprintf("activity %d (%s): %s", current, format, importutil.SafeErrorReason(postErr)))
					continue
				}
			}
			reviewGear()
			result.Skipped++
			tracker.Completed(ctx, actResult.ActivityID)
			continue
		}

		contentType := "application/octet-stream"
		if format == "gpx" || format == "tcx" {
			contentType = "application/xml"
		}
		// L34: Apply filepath.Base to prevent directory components in stored file names.
		safeFileName := filepath.Base(ref.fileName)
		var fileID string
		if params.ShadowFS != nil {
			rec, putErr := params.ShadowFS.Put(ctx, shadowfs.FileEntry{
				UserID:      params.UserID,
				FileType:    "activity",
				ContentType: contentType,
				FileName:    safeFileName,
				SizeBytes:   int64(len(fileBytes)),
				FileHash:    hashStr,
				Tags:        shadowfs.ActivitySchemaTags(importer.ActivitySchemaTagsInputFromData(format, "garmin", data)),
			}, bytes.NewReader(fileBytes))
			if putErr != nil {
				reason := importutil.SafeErrorReason(putErr)
				tracker.Error(ctx, errors.New(reason))
				result.Fail(importutil.FailedFileNotStored, ref.fileName, fmt.Sprintf("activity %d (%s): %s", current, format, reason))
				continue
			} else {
				fileID = rec.ID
			}
		}

		// New activity inserted — run PostProcess (streams, track, heatmap, Stage 1, NATS…)
		postErr := params.ImportService.PostProcess(ctx, params.UserID, actResult.ActivityID, data, fileID, format, ref.fileName, actResult.Origin())
		reviewGear()
		if postErr != nil {
			tracker.Error(ctx, postErr)
			result.Fail(importutil.FailedProcessing, ref.fileName, fmt.Sprintf("activity %d (%s): %s", current, format, importutil.SafeErrorReason(postErr)))
			continue
		}
		tracker.Completed(ctx, actResult.ActivityID)
		result.Imported++
	}

	if err := links.store(ctx, params); err != nil {
		slog.Warn("garmin activities: cannot link activity IDs", "module", "activities", "reason", importutil.LogReason(err))
		result.Fail(importutil.FailedProcessing, "", importutil.SafeErrorReason(err))
	}
	slog.Info("garmin activities import done", "imported", result.Imported, "skipped", result.Skipped, "errors", len(result.Errors))
	return result, nil
}

type activitySummaryIndex struct {
	byStartTime      map[int64]int64           // activity ID by start time in Unix seconds; 0 when several share it
	childrenByParent map[int64]map[int64]int64 // the same for the legs of each parent activity ID
	sharedStart      map[int64][]int64         // activity IDs by start time where several share it
	activityType     map[int64]string          // Garmin Connect's activity type by activity ID
	complete         bool
}

// loadActivitySummaryIndex reads all *_summarizedActivities.json files from the export.
//
// Background: UploadedFiles ZIP entries are named "<email>_<uploadFileID>.fit" where the
// upload file ID is NOT the Garmin Connect activity ID shown in connect.garmin.com URLs.
// The real activity IDs are in summarizedActivities.json, keyed by start time.
//
// Legs of a multisport recording (those carrying a positive parentId) are kept apart
// because only the parent recording has an uploaded file and the first leg shares the
// parent's start timestamp.
func loadActivitySummaryIndex(src ExportSource, result *ImportResult) activitySummaryIndex {
	m := make(map[int64]int64)
	childrenByParent := make(map[int64]map[int64]int64)
	sharedStart := make(map[int64][]int64)
	activityType := make(map[int64]string)
	complete := readActivitySummaries(src, result, func(a activitySummary) {
		if raw := garminActivityTypeKey(a.ActivityType); raw != "" {
			activityType[a.ActivityID] = raw
		}
		if a.StartTimeGmt <= 0 {
			return
		}
		ids := m
		if a.ParentID > 0 {
			parentID := int64(a.ParentID)
			if childrenByParent[parentID] == nil {
				childrenByParent[parentID] = make(map[int64]int64)
			}
			ids = childrenByParent[parentID]
		}
		ts := int64(a.StartTimeGmt / 1000)
		if prev, exists := ids[ts]; exists && prev != a.ActivityID {
			ids[ts] = 0 // ambiguous — two distinct activities with same start second
			if a.ParentID <= 0 {
				for _, id := range []int64{prev, a.ActivityID} {
					if id != 0 && !slices.Contains(sharedStart[ts], id) {
						sharedStart[ts] = append(sharedStart[ts], id)
					}
				}
			}
			return
		}
		ids[ts] = a.ActivityID
	})
	slog.Info("garmin activities: loaded summarizedActivities ID map", "entries", len(m))
	return activitySummaryIndex{m, childrenByParent, sharedStart, activityType, complete}
}

// LoadTopLevelActivityIDs returns the distinct Garmin Connect IDs of all
// recordings in the export, without the legs of multisport recordings.
func LoadTopLevelActivityIDs(src ExportSource) []int64 {
	var ids []int64
	readActivitySummaries(src, &ImportResult{}, func(a activitySummary) {
		if a.ParentID <= 0 {
			ids = append(ids, a.ActivityID)
		}
	})
	slices.Sort(ids)
	return slices.Compact(ids)
}

type activitySummary struct {
	ActivityID   int64   `json:"activityId"`
	ParentID     float64 `json:"parentId"`
	StartTimeGmt float64 `json:"startTimeGmt"` // Unix milliseconds
	ActivityType any     `json:"activityType"` // a key or an object with a key
}

// readActivitySummaries visits every entry with an activity ID in the export's
// summary files and reports whether all files could be read.
func readActivitySummaries(src ExportSource, result *ImportResult, visit func(activitySummary)) bool {
	files, err := src.FindFiles("DI_CONNECT/DI-Connect-Fitness/*_summarizedActivities.json")
	complete := err == nil
	for i, f := range files {
		var root []struct {
			Activities []activitySummary `json:"summarizedActivitiesExport"`
		}
		if err := src.ReadJSON(f, &root); err != nil {
			complete = false
			reason := importutil.SafeErrorReason(err)
			result.Fail(importutil.FailedFileUnreadable, f, fmt.Sprintf("activity summary file %d (json): %s", i+1, reason))
			slog.Warn("garmin activities: cannot read summarizedActivities", "module", "activities", "file_index", i+1, "format", "json", "reason", importutil.LogReason(err))
			continue
		}
		for _, section := range root {
			for _, a := range section.Activities {
				if a.ActivityID > 0 {
					visit(a)
				}
			}
		}
	}
	return complete
}

const garminActivityIDMatchWindowSec = 60

// resolveGarminActivityID returns the real Garmin Connect activity ID for an activity
// with the given start time. It checks for an exact second match first and otherwise
// accepts a unique nearest match within ±60 seconds. Returns 0 if the map is empty,
// no entry falls within the window, or the nearest match is ambiguous (duplicate
// timestamp or equidistant neighbors). In all 0 cases backfillPlatformIDs skips the
// write, leaving any existing correct value untouched. The upload file ID from the
// filename is never stored directly: it is not a Garmin Connect activity ID and would
// produce broken deep-links.
func resolveGarminActivityID(activityIDMap map[int64]int64, startTime time.Time) int64 {
	if len(activityIDMap) == 0 || startTime.IsZero() {
		return 0
	}
	ts := startTime.Unix()
	if id, ok := activityIDMap[ts]; ok {
		return id // 0 means ambiguous at exact second
	}
	for delta := int64(1); delta <= garminActivityIDMatchWindowSec; delta++ {
		idMinus, okMinus := activityIDMap[ts-delta]
		idPlus, okPlus := activityIDMap[ts+delta]
		if okMinus && okPlus {
			return 0 // equidistant tie
		}
		if okMinus {
			return idMinus // 0 if nearest bucket itself is ambiguous
		}
		if okPlus {
			return idPlus // 0 if nearest bucket itself is ambiguous
		}
	}
	return 0
}

// matchGarminLegs returns the Garmin Connect ID of each leg, or 0. Every ID
// belongs to one leg: exact start times come first, and the rest is matched
// nearby only where that is unique.
func matchGarminLegs(byStartTime map[int64]int64, legs []*model.ActivityData) []int64 {
	ids := make([]int64, len(legs))
	open := maps.Clone(byStartTime)
	for i, leg := range legs {
		start := leg.StartedAt.Unix()
		ids[i] = byStartTime[start]
		delete(open, start)
	}
	uses := make(map[int64]int)
	for i, leg := range legs {
		if _, exact := byStartTime[leg.StartedAt.Unix()]; !exact {
			ids[i] = resolveGarminActivityID(open, leg.StartedAt)
		}
		uses[ids[i]]++
	}
	for i, id := range ids {
		if uses[id] > 1 {
			ids[i] = 0
		}
	}
	return ids
}

func loadGearActivityAssignments(src ExportSource, result *ImportResult) (map[int64][][]string, bool) {
	files, err := src.FindFiles("DI_CONNECT/DI-Connect-Fitness/*_gear.json")
	if err != nil || len(files) == 0 {
		return nil, err == nil
	}
	type section struct {
		GearDTOS         json.RawMessage `json:"gearDTOS"`
		GearActivityDTOs json.RawMessage `json:"gearActivityDTOs"`
	}
	var entries []garminGearActivityEntry
	pkToUUID := make(map[int64]string)
	complete := true
	for i, f := range files {
		var root []section
		if err := src.ReadJSON(f, &root); err != nil {
			complete = false
			reason := importutil.SafeErrorReason(err)
			result.Fail(importutil.FailedFileUnreadable, f, fmt.Sprintf("activity gear file %d (json): %s", i+1, reason))
			slog.Warn("garmin activities: cannot read gear assignments", "file_index", i+1, "reason", importutil.LogReason(err))
			continue
		}
		for _, part := range root {
			var identities []json.RawMessage
			if len(part.GearDTOS) > 0 && json.Unmarshal(part.GearDTOS, &identities) != nil {
				complete = false
			}
			for _, raw := range identities {
				var identity struct {
					PK   int64  `json:"gearPk"`
					UUID string `json:"uuid"`
				}
				if json.Unmarshal(raw, &identity) != nil || identity.PK < 0 {
					complete = false
					continue
				}
				if !recordGearIdentity(pkToUUID, identity.PK, identity.UUID) {
					complete = false
				}
			}
			group, err := decodeGearActivityDTOs(part.GearActivityDTOs)
			if err != nil {
				complete = false
				result.Fail(importutil.FailedFileUnreadable, f, fmt.Sprintf("activity gear file %d (json): invalid format", i+1))
				slog.Warn("garmin activities: invalid gear assignments", "file_index", i+1, "reason", "invalid format")
			}
			entries = append(entries, group...)
		}
	}
	assignments := map[int64][][]string{}
	for _, entry := range entries {
		activityID, gearIDs := parseGearActivityAssignment(entry.raw, entry.fallbackGearPk, pkToUUID)
		if activityID <= 0 || len(gearIDs) == 0 {
			complete = false
			continue
		}
		assignments[activityID] = append(assignments[activityID], gearIDs)
	}
	return assignments, complete
}

type garminGearActivityEntry struct {
	raw            json.RawMessage
	fallbackGearPk int64
}

func decodeGearActivityDTOs(raw json.RawMessage) ([]garminGearActivityEntry, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	switch trimmed[0] {
	case '[':
		var list []json.RawMessage
		if err := json.Unmarshal(trimmed, &list); err != nil {
			return nil, err
		}
		entries := make([]garminGearActivityEntry, 0, len(list))
		for _, item := range list {
			entries = append(entries, garminGearActivityEntry{raw: item})
		}
		return entries, nil
	case '{':
		var grouped map[string]json.RawMessage
		if err := json.Unmarshal(trimmed, &grouped); err != nil {
			return nil, err
		}
		keys := make([]string, 0, len(grouped))
		for k := range grouped {
			keys = append(keys, k)
		}
		slices.SortFunc(keys, compareGarminGearPKKeys)
		var entries []garminGearActivityEntry
		var invalid error
		for _, key := range keys {
			fallbackPk, err := strconv.ParseInt(strings.TrimSpace(key), 10, 64)
			var rows []json.RawMessage
			if err != nil || fallbackPk <= 0 || json.Unmarshal(grouped[key], &rows) != nil || rows == nil {
				invalid = errors.New("invalid gear assignment group")
				continue
			}
			for _, item := range rows {
				entries = append(entries, garminGearActivityEntry{
					raw:            item,
					fallbackGearPk: fallbackPk,
				})
			}
		}
		return entries, invalid
	default:
		return nil, fmt.Errorf("unexpected gearActivityDTOs JSON token %q", trimmed[0])
	}
}

func compareGarminGearPKKeys(a, b string) int {
	na, errA := strconv.ParseInt(strings.TrimSpace(a), 10, 64)
	nb, errB := strconv.ParseInt(strings.TrimSpace(b), 10, 64)
	switch {
	case errA == nil && errB == nil:
		if c := cmp.Compare(na, nb); c != 0 {
			return c
		}
		return cmp.Compare(a, b)
	case errA == nil:
		return -1
	case errB == nil:
		return 1
	default:
		return cmp.Compare(a, b)
	}
}

func parseGearActivityAssignment(raw json.RawMessage, fallbackGearPk int64, pkToUUID map[int64]string) (int64, []string) {
	obj, err := decodeGearFields(raw)
	if err != nil {
		return 0, nil
	}
	activityID, ok := gearNumber(obj, "activityId", "activityID", "activityPk", "activityPK")
	if !ok || activityID == 0 {
		return 0, nil
	}
	gearPk, ok := gearNumber(obj, "gearPk", "gearId", "gearID")
	if !ok || (gearPk != 0 && fallbackGearPk != 0 && gearPk != fallbackGearPk) {
		return 0, nil
	}
	if gearPk == 0 {
		gearPk = fallbackGearPk
	}
	gearUUID := stringValue(obj["gearUuid"], obj["gearUUID"], obj["uuid"])
	if mapped, known := pkToUUID[gearPk]; known {
		if mapped == "" || (gearUUID != "" && mapped != gearUUID) {
			return 0, nil
		}
		gearUUID = mapped
	}
	var gearIDs []string
	if gearUUID != "" {
		gearIDs = append(gearIDs, gearUUID)
	}
	if gearPk != 0 {
		gearIDs = append(gearIDs, fmt.Sprintf("pk:%d", gearPk))
	}
	return activityID, gearIDs
}

func loadGarminActivityGear(ctx context.Context, params ImportParams, assignments map[int64][][]string) (map[string]string, error) {
	keys := map[string]struct{}{}
	for _, groups := range assignments {
		for _, candidates := range groups {
			for _, key := range candidates {
				keys[key] = struct{}{}
			}
		}
	}
	return params.DB.GearIDsByGarminID(ctx, params.UserID, slices.Collect(maps.Keys(keys)))
}

func resolveGarminActivityGear(gearByKey map[string]string, groups [][]string) []string {
	var ids []string
	for _, candidates := range groups {
		for _, key := range candidates {
			id, ok := gearByKey[key]
			if !ok {
				continue
			}
			if !slices.Contains(ids, id) {
				ids = append(ids, id)
			}
			break
		}
	}
	return ids
}

// recordedGear is the gear an export recorded for its activities.
type recordedGear struct {
	params      ImportParams
	assignments map[int64][][]string // by activity ID, each item with all its Garmin IDs
	sharedStart map[int64][]int64    // activity IDs that cannot be told apart by start time
	byKey       map[string]string    // gear of the account by Garmin ID
	known       bool                 // false if the export could not be read completely
	account     importutil.AccountGear
	canAsk      bool // the account can be asked about gear the export leaves open
}

func loadRecordedGear(ctx context.Context, params ImportParams, summaries activitySummaryIndex, result *ImportResult) (*recordedGear, error) {
	assignments, complete := loadGearActivityAssignments(params.Source, result)
	byKey, err := loadGarminActivityGear(ctx, params, assignments)
	if err != nil {
		return nil, err
	}
	canAsk, err := params.DB.WorkshopTakenOver(ctx, params.UserID)
	return &recordedGear{params: params, assignments: assignments, sharedStart: summaries.sharedStart, byKey: byKey,
		known: complete && (summaries.complete || len(assignments) == 0), canAsk: canAsk}, err
}

// of returns the gear of the account recorded for an activity. unavailable
// reports that the export leaves the gear unknown, open that the account has
// to add at least one item itself.
func (g *recordedGear) of(garminActivityID int64) (gearIDs []string, unavailable, open bool) {
	groups := g.assignments[garminActivityID]
	gearIDs = resolveGarminActivityGear(g.byKey, groups)
	unavailable = len(gearIDs) == 0 && (!g.known || len(groups) != 0)
	return gearIDs, unavailable, unavailable || slices.ContainsFunc(groups, func(item []string) bool {
		return len(resolveGarminActivityGear(g.byKey, [][]string{item})) == 0
	})
}

// assignActivity gives an activity its recorded gear and reports whether gear
// stays unassigned without the account being asked. If several exported
// activities share its start time, their gear is only proposed. A recording of
// several sports that is not split into legs gets none, because the export does
// not tell which sport used it.
func (g *recordedGear) assignActivity(data *model.ActivityData, garminActivityID int64) (open bool) {
	if data.SportType == "multisport" {
		return len(g.assignments[garminActivityID]) != 0
	}
	if garminActivityID == 0 {
		var candidates []string
		for _, id := range g.sharedStart[data.StartedAt.Unix()] {
			gearIDs, _, _ := g.of(id)
			for _, gearID := range gearIDs {
				if !slices.Contains(candidates, gearID) {
					candidates = append(candidates, gearID)
				}
			}
		}
		if len(candidates) > 0 {
			importer.ProposeRecordedGear(data, candidates...)
			return !g.canAsk
		}
	}
	data.ImportGearIDs, data.ImportGearUnavailable, open = g.of(garminActivityID)
	return open
}

// assignRecording gives the legs of a multisport recording the gear recorded
// for them. Gear recorded for the whole is distributed by sport among the legs
// that name none; what fits none of them stays with the recording unless a leg
// names its own. The result reports whether gear was left open.
func (g *recordedGear) assignRecording(ctx context.Context, meta *importer.ImportMetadata, legIDs []int64, legs []*model.ActivityData) (open bool, err error) {
	var undeclared []*model.ActivityData
	var assigned []string
	for i, leg := range legs {
		var legOpen bool
		leg.ImportGearIDs, leg.ImportGearUnavailable, legOpen = g.of(legIDs[i])
		open = open || legOpen
		assigned = append(assigned, leg.ImportGearIDs...)
		if len(g.assignments[legIDs[i]]) == 0 {
			undeclared = append(undeclared, leg)
		}
	}
	declared := len(undeclared) < len(legs)
	shared, unavailable, sharedOpen := g.of(meta.GarminActivityID)
	open = open || sharedOpen
	shared = slices.DeleteFunc(shared, func(id string) bool { return slices.Contains(assigned, id) })
	if len(shared) == 0 {
		meta.ImportGearUnavailable = unavailable && !declared
		return open, nil
	}
	if g.account == nil {
		if g.account, err = importutil.LoadGear(ctx, g.params.DB, g.params.UserID); err != nil {
			return open, err
		}
	}
	rest, undecided := importer.AssignRecordedGear(undeclared, g.account.Select(shared), true, g.canAsk)
	open = open || undecided
	if declared {
		return open || len(rest) > 0, nil
	}
	meta.ImportGearIDs = rest
	return open, nil
}

// isActivityFile returns true for FIT, GPX, TCX files (not CSV etc.)
func isActivityFile(name string) bool {
	lower := strings.ToLower(name)
	return strings.HasSuffix(lower, ".fit") ||
		strings.HasSuffix(lower, ".gpx") ||
		strings.HasSuffix(lower, ".tcx")
}
