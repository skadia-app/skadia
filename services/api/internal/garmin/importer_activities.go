package garmin

import (
	"archive/zip"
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
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/fitimport"
	"github.com/skadia-app/skadia/services/api/internal/gpximport"
	"github.com/skadia-app/skadia/services/api/internal/importer"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
	"github.com/skadia-app/skadia/services/api/internal/tcximport"
)

// ActivitiesImporter imports FIT/GPX/TCX files from Garmin UploadedFiles ZIPs.
//
// Real Garmin export structure:
//
//	DI_CONNECT/DI-Connect-Uploaded-Files/UploadedFiles_0-_Part1.zip
//	  → files named: <email>_<activityId>_<originalFilename>.<ext>
//	    e.g. user@example.com_100000000001_1000000001.gpx
//
// The middle segment (second underscore-separated token after the email) is the Garmin activity ID.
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
			if zr.IsActivityCandidate(index) {
				count++
			}
		}
		zr.Close()
	}
	return count > 0 || unreadable, count, nil
}

// IsActivityCandidate applies the same cached FIT probe to scan and import.
func (zr *ExportZIP) IsActivityCandidate(index int) bool {
	_, ok := zr.activityCandidate(index)
	return ok
}

func (zr *ExportZIP) activityCandidate(index int) (*fitProbe, bool) {
	f := zr.File[index]
	if !strings.HasSuffix(strings.ToLower(f.Name), ".fit") {
		return nil, isActivityFile(f.Name)
	}
	p := zr.probe(index)
	kind, err := p.classify(nil)
	return p, err != nil || kind == fitFileTypeActivity
}

// TODO(visibility): Extend loadActivityIDMap to also extract the "rule" field ("private"/"public")
// per activity and map it to data.Visibility during import.

func (a *ActivitiesImporter) Import(ctx context.Context, params ImportParams) (*ImportResult, error) {
	result := &ImportResult{}

	zips, err := params.Source.FindFiles("DI_CONNECT/DI-Connect-Uploaded-Files/UploadedFiles_*.zip")
	if err != nil || len(zips) == 0 {
		slog.Warn("garmin activities: no uploaded files ZIPs found")
		return result, err
	}

	// Count total files for progress reporting
	total := 0
	type fileRef struct {
		zipPath  string
		fileName string
		entry    int
		crc      uint32
		info     os.FileInfo
		probe    *fitProbe
	}
	var allFiles []fileRef

	for zipIdx, z := range zips {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		zr, err := OpenExportZIP(params.Source, z)
		if err != nil {
			result.Errors = append(result.Errors, fmt.Sprintf("activity file %d (zip): %s", zipIdx+1, importutil.SafeErrorReason(err)))
			slog.Warn("garmin activities: cannot open zip", "module", "activities", "zip_index", zipIdx+1, "format", "zip", "reason", importutil.LogReason(err))
			continue
		}
		for index, f := range zr.File {
			if ctx.Err() != nil {
				break
			}
			probe, ok := zr.activityCandidate(index)
			if !ok {
				continue
			}
			allFiles = append(allFiles, fileRef{zipPath: z, fileName: f.Name, entry: index, crc: f.CRC32, info: zr.info, probe: probe})
			total++
		}
		zr.Close()
	}

	if err := ctx.Err(); err != nil {
		return result, err
	}
	slog.Info("garmin activities: found activity files", "count", total)

	// Build a map from start time → real Garmin Connect activity ID (plus child
	// legs keyed by parent ID so multisport leg gear can be resolved too).
	// UploadedFiles filenames contain upload file IDs, not the activity IDs shown
	// in Garmin Connect URLs — the summarizedActivities JSON has the real IDs.
	activityIDMap, childActivityIDs, idsOK := loadActivitySummaryIndex(params.Source, result)
	gearAssignments, gearOK := loadGearActivityAssignments(params.Source, result)
	gearByKey, err := loadGarminActivityGear(ctx, params, gearAssignments)
	if err != nil {
		slog.Warn("garmin activities: cannot load gear", "reason", importutil.LogReason(err))
		return result, fmt.Errorf("load activity gear: %w", err)
	}

	// importGear returns the linked gear of an exported activity and whether the
	// export left its assignment unknown.
	importGear := func(garminActivityID int64) ([]string, bool) {
		groups := gearAssignments[garminActivityID]
		gearIDs := resolveGarminActivityGear(gearByKey, groups)
		return gearIDs, len(gearIDs) == 0 && (!gearOK || (!idsOK && len(gearAssignments) != 0) || len(groups) != 0)
	}

	// Files are ordered by archive, so only one reader needs to stay open.
	var currentZIP *ExportZIP
	var zipPath string
	defer func() {
		if currentZIP != nil {
			currentZIP.Close()
		}
	}()
	readActivity := func(ref fileRef) ([]byte, error) {
		if currentZIP == nil || zipPath != ref.zipPath {
			if currentZIP != nil {
				currentZIP.Close()
			}
			zipPath = ref.zipPath
			var err error
			currentZIP, err = OpenExportZIP(params.Source, zipPath)
			if err != nil {
				return nil, err
			}
		}
		// Use the entry index to distinguish duplicate names in an archive.
		if ref.entry >= len(currentZIP.File) || currentZIP.File[ref.entry].Name != ref.fileName ||
			currentZIP.File[ref.entry].CRC32 != ref.crc || !os.SameFile(currentZIP.info, ref.info) ||
			currentZIP.info.Size() != ref.info.Size() || !currentZIP.info.ModTime().Equal(ref.info.ModTime()) {
			return nil, zip.ErrFormat
		}
		return readZipEntry(currentZIP.File[ref.entry])
	}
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

		fileBytes, err := readActivity(ref)
		if err != nil {
			reason := importutil.SafeErrorReason(err)
			slog.Warn("garmin activities: cannot read entry from zip", "module", "activities", "index", current, "format", fileFmt, "reason", importutil.LogReason(err))
			result.Errors = append(result.Errors, fmt.Sprintf("activity %d (%s): %s", current, fileFmt, reason))
			tracker.Error(ctx, errors.New(reason))
			continue
		}

		// Detect format
		format := importutil.DetectFormat(fileBytes, ref.fileName)
		if format == "" {
			result.Skipped++
			tracker.Skipped(ctx, "format_unsupported", nil)
			continue
		}

		// For FIT files: skip non-activity types (monitoring, HRV, steps etc.) silently.
		// These are processed by importMonitoringFITs; trying to parse them as activities
		// would always fail with "no session message".
		if format == "fit" {
			// A failed probe may still be recoverable by the activity parser
			// (for example, legacy base types repaired during decoding).
			if ft, err := ref.probe.classify(fileBytes); err == nil && ft != fitFileTypeActivity {
				result.Skipped++
				tracker.Skipped(ctx, "not_activity_type", nil)
				continue
			}
		}

		// For FIT files: try multi-session parsing first (e.g. triathlons)
		var data *model.ActivityData
		if format == "fit" && params.ImportService != nil {
			sessions, parseErr := fitimport.ParseMultiSessionFIT(fileBytes, ref.fileName)
			if parseErr != nil {
				reason := importutil.SafeErrorReason(parseErr)
				tracker.Error(ctx, errors.New(reason))
				result.Errors = append(result.Errors, fmt.Sprintf("activity %d (%s): %s", current, format, reason))
				continue
			}
			if len(sessions) == 1 {
				data = sessions[0]
			}
			if len(sessions) > 1 {
				// Date filter before hashing, gear lookup, or storing the original.
				if !params.Options.InDateRange(sessions[0].StartedAt) {
					result.Skipped++
					tracker.Skipped(ctx, "date_filtered", nil)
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

				parentGarminID := resolveGarminActivityID(activityIDMap, sessions[0].StartedAt)
				meta := importer.ImportMetadata{
					GarminActivityID: parentGarminID,
					SourcePlatform:   "garmin",
					ConflictStrategy: params.Options.ConflictStrategy,
				}
				legActivityIDs := childActivityIDs[parentGarminID]
				legGear := false
				for _, leg := range sessions {
					leg.ImportGearIDs, leg.ImportGearUnavailable = importGear(resolveGarminActivityID(legActivityIDs, leg.StartedAt))
					legGear = legGear || len(leg.ImportGearIDs) != 0
				}
				// Gear on the recording as a whole only counts when no leg names its own.
				if !legGear {
					meta.ImportGearIDs, meta.ImportGearUnavailable = importGear(parentGarminID)
				}

				// Defer ShadowFS.Put until ProcessMultisport confirms the original
				// must actually be persisted (skipping duplicates without writing).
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
							return "", putErr
						}
						return rec.ID, nil
					}
				}

				msResult, msErr := params.ImportService.ProcessMultisport(ctx, params.UserID, sessions, fileBytes, hashStr, "", "fit", ref.fileName, meta)
				if msErr != nil {
					reason := importutil.SafeErrorReason(msErr)
					slog.Warn("garmin activities: multisport import failed", "module", "activities", "index", current, "format", format, "sessions", len(sessions), "reason", importutil.LogReason(msErr))
					result.Errors = append(result.Errors, fmt.Sprintf("activity %d (%s): %s", current, format, reason))
					tracker.Error(ctx, errors.New(reason))
				} else if msResult.Status == "skipped" {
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

		// Parse activity file (Garmin-specific: FIT/GPX/TCX)

		switch format {
		case "fit":
			if data == nil {
				data, err = fitimport.ParseFIT(bytes.NewReader(fileBytes), ref.fileName)
			}
		case "gpx":
			data, err = gpximport.ParseGPX(bytes.NewReader(fileBytes), ref.fileName)
		case "tcx":
			data, err = tcximport.ParseTCX(bytes.NewReader(fileBytes), ref.fileName)
		}
		if err != nil {
			reason := importutil.SafeErrorReason(err)
			slog.Warn("garmin activities: parse failed", "module", "activities", "index", current, "format", format, "reason", importutil.LogReason(err))
			result.Errors = append(result.Errors, fmt.Sprintf("activity %d (%s): %s", current, format, reason))
			tracker.Error(ctx, errors.New(reason))
			continue
		}

		// Date filter
		if !params.Options.InDateRange(data.StartedAt) {
			result.Skipped++
			tracker.Skipped(ctx, "date_filtered", nil)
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
			GarminActivityID: resolveGarminActivityID(activityIDMap, data.StartedAt),
			SourcePlatform:   "garmin",
			ConflictStrategy: params.Options.ConflictStrategy,
		}
		// Like FIT multi-session imports, multisport GPX imports do not use archive gear links.
		if data.SportType != "multisport" {
			data.ImportGearIDs, data.ImportGearUnavailable = importGear(meta.GarminActivityID)
		}
		actResult, processErr := params.ImportService.ProcessActivity(ctx, params.UserID, data, fileBytes, meta)
		if processErr != nil {
			reason := importutil.SafeErrorReason(processErr)
			slog.Error("garmin activities: ProcessActivity failed", "module", "activities", "index", current, "format", format, "reason", importutil.LogReason(processErr))
			result.Errors = append(result.Errors, fmt.Sprintf("activity %d (%s): %s", current, format, reason))
			tracker.Error(ctx, errors.New(reason))
			continue
		}

		if actResult.Status == "skipped" {
			result.Skipped++
			tracker.Skipped(ctx, "duplicate", &actResult.ActivityID)
			continue
		}

		// Store an original on creation or after an earlier link failure.
		// For enriched/replaced the file already exists in storage — uploading again creates
		// duplicate ShadowFS records (M20).
		if !actResult.ResumeStorage && actResult.Status != "created" {
			if actResult.ShouldPostProcess() {
				if postErr := params.ImportService.PostProcess(ctx, params.UserID, actResult.ActivityID, data, "", format, ref.fileName, actResult.Origin()); postErr != nil {
					tracker.Error(ctx, postErr)
					result.Errors = append(result.Errors, fmt.Sprintf("activity %d (%s): %s", current, format, importutil.SafeErrorReason(postErr)))
					continue
				}
			}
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
				result.Errors = append(result.Errors, fmt.Sprintf("activity %d (%s): %s", current, format, reason))
				continue
			} else {
				fileID = rec.ID
			}
		}

		// New activity inserted — run PostProcess (streams, track, heatmap, Stage 1, NATS…)
		if postErr := params.ImportService.PostProcess(ctx, params.UserID, actResult.ActivityID, data, fileID, format, ref.fileName, actResult.Origin()); postErr != nil {
			tracker.Error(ctx, postErr)
			result.Errors = append(result.Errors, fmt.Sprintf("activity %d (%s): %s", current, format, importutil.SafeErrorReason(postErr)))
			continue
		}
		tracker.Completed(ctx, actResult.ActivityID)
		result.Imported++
	}

	slog.Info("garmin activities import done", "imported", result.Imported, "skipped", result.Skipped, "errors", len(result.Errors))
	return result, nil
}

// loadActivityIDMap reads all *_summarizedActivities.json files from the export and builds
// a map from activity start time (Unix seconds) to the real Garmin Connect activity ID.
//
// Background: UploadedFiles ZIP entries are named "<email>_<uploadFileID>.fit" where the
// upload file ID is NOT the Garmin Connect activity ID shown in connect.garmin.com URLs.
// The real activity IDs are in summarizedActivities.json, keyed by start time.
//
// Child activities (those carrying a positive parentId, e.g. individual legs of a
// multisport recording) are excluded because only the parent recording has an uploaded
// file and the first leg shares the parent's start timestamp.
// Timestamps shared by multiple distinct top-level activities map to 0 (ambiguous).
func loadActivityIDMap(src ExportSource, result *ImportResult) (map[int64]int64, bool) {
	topLevel, _, complete := loadActivitySummaryIndex(src, result)
	return topLevel, complete
}

// loadActivitySummaryIndex returns the map of loadActivityIDMap and, per parent
// activity ID, the same kind of map for its legs.
func loadActivitySummaryIndex(src ExportSource, result *ImportResult) (map[int64]int64, map[int64]map[int64]int64, bool) {
	files, err := src.FindFiles("DI_CONNECT/DI-Connect-Fitness/*_summarizedActivities.json")
	if err != nil || len(files) == 0 {
		return nil, nil, err == nil
	}
	type entry struct {
		ActivityID   int64   `json:"activityId"`
		ParentID     float64 `json:"parentId"`
		StartTimeGmt float64 `json:"startTimeGmt"` // Unix milliseconds
	}
	type fileRoot []struct {
		Activities []entry `json:"summarizedActivitiesExport"`
	}
	m := make(map[int64]int64)
	childrenByParent := make(map[int64]map[int64]int64)
	complete := true
	for fileIdx, f := range files {
		var root fileRoot
		if err := src.ReadJSON(f, &root); err != nil {
			complete = false
			result.Errors = append(result.Errors, fmt.Sprintf("activity summary file %d (json): %s", fileIdx+1, importutil.SafeErrorReason(err)))
			slog.Warn("garmin activities: cannot read summarizedActivities", "module", "activities", "file_index", fileIdx+1, "format", "json", "reason", importutil.LogReason(err))
			continue
		}
		for _, section := range root {
			for _, a := range section.Activities {
				if a.ActivityID <= 0 || a.StartTimeGmt <= 0 {
					continue
				}
				ts := int64(a.StartTimeGmt / 1000)
				if a.ParentID > 0 {
					parentID := int64(a.ParentID)
					childMap := childrenByParent[parentID]
					if childMap == nil {
						childMap = make(map[int64]int64)
						childrenByParent[parentID] = childMap
					}
					if prev, exists := childMap[ts]; exists {
						if prev != a.ActivityID {
							childMap[ts] = 0
						}
						continue
					}
					childMap[ts] = a.ActivityID
					continue
				}
				if prev, exists := m[ts]; exists {
					if prev != a.ActivityID {
						m[ts] = 0 // ambiguous — two distinct top-level activities with same start second
					}
					continue
				}
				m[ts] = a.ActivityID
			}
		}
	}
	slog.Info("garmin activities: loaded summarizedActivities ID map", "entries", len(m))
	return m, childrenByParent, complete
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
			result.Errors = append(result.Errors, fmt.Sprintf("activity gear file %d (json): %s", i+1, reason))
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
				result.Errors = append(result.Errors, fmt.Sprintf("activity gear file %d (json): invalid format", i+1))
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

// isActivityFile returns true for FIT, GPX, TCX files (not CSV etc.)
func isActivityFile(name string) bool {
	lower := strings.ToLower(name)
	return strings.HasSuffix(lower, ".fit") ||
		strings.HasSuffix(lower, ".gpx") ||
		strings.HasSuffix(lower, ".tcx")
}

// ExtractActivityID parses the Garmin activity ID from the filename.
// Format: <email>_<activityId>_<rest>.<ext>
// The email may contain underscore-like segments (it uses @ and .) so we split smartly.
// Exported so that scan handlers in the handler package can reuse the same logic.
func ExtractActivityID(filename string) int64 {
	return extractActivityID(filename)
}

// extractActivityID is the internal implementation.
func extractActivityID(filename string) int64 {
	// Strip directory component
	base := filepath.Base(filename)
	// Strip extension
	noExt := strings.TrimSuffix(base, filepath.Ext(base))
	// Split by underscore; the activity ID is the numeric token after the email
	// The email ends at the "@" sign – find position of first "_" after "@"
	atIdx := strings.Index(noExt, "@")
	if atIdx < 0 {
		// No "@" – try simple split: first segment is email/prefix, second is ID
		parts := strings.SplitN(noExt, "_", 3)
		if len(parts) >= 2 {
			id, _ := strconv.ParseInt(parts[1], 10, 64)
			return id
		}
		return 0
	}
	// Find the first "_" after the "@"
	afterAt := noExt[atIdx:]
	_, after, ok := strings.Cut(afterAt, "_")
	if !ok {
		return 0
	}
	rest := after
	// rest is now "<activityId>_<originalFilename>"
	parts := strings.SplitN(rest, "_", 2)
	id, _ := strconv.ParseInt(parts[0], 10, 64)
	return id
}
