package garmin

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/muktihari/fit/decoder"
	"github.com/muktihari/fit/profile/basetype"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"
	"github.com/muktihari/fit/proto"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/importdiag"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
	"github.com/skadia-app/skadia/services/api/internal/shadowfs"
)

// Garmin monitoring FIT file types found in UploadedFiles ZIPs.
const (
	fitFileTypeActivity        = 4  // Standard activity (Laufen, Radfahren etc.)
	fitFileTypeSport           = 3  // Sport profile
	fitFileTypeWorkout         = 5  // Workout definition
	fitFileTypeCourse          = 6  // Course/route
	fitFileTypeWeight          = 9  // Weight scale data
	fitFileTypeMonitoringA     = 15 // Monitoring A (hourly device monitoring)
	fitFileTypeMonitoringDaily = 28 // Monitoring daily aggregates
	fitFileTypeMonitoringB     = 32 // Monitoring B
	fitFileTypeSegment         = 34 // Segment definition
	fitFileTypeMetrics         = 44 // Training readiness (msg 369); contains no HRV
	fitFileTypeSleep           = 49 // Sleep data
	fitFileTypeSpO2            = 58 // Blood oxygen (SpO2)
	fitFileTypeMonitorMain     = 68 // HRV status (msg 370) and 5-minute HRV of the night (msg 371)
)

// monitoringFITResult holds all health data extracted from a single monitoring FIT file.
type monitoringFITResult struct {
	// From hrv_status_summary (msg 370): daily HRV status and baseline.
	HRVSnapshots []model.HealthHRVSnapshot

	// From hrv_value (msg 371): 5-min night RMSSD.
	HRVNightValues []model.HealthHRVNightValue

	// From MonitoringHrData (msg 211).
	RestingHR restingHR

	// From proprietary msg 369 (Training Readiness): daily readiness score and factors.
	TrainingReadiness []*model.HealthReadinessScore
}

// monitoringImport carries the state of one module run across its archives.
type monitoringImport struct {
	ImportResult
	params   ImportParams
	batchID  *string
	window   monitoringWindow
	total    int
	current  int
	reported time.Time // last progress report
	failed   int
}

// runMonitoringFITs imports the recognized non-activity FIT entries. It retains
// per-file failures while an interrupted parent context stops all further work.
func runMonitoringFITs(ctx context.Context, params ImportParams, total int) *monitoringImport {
	run := &monitoringImport{params: params, total: total}
	if ctx.Err() != nil {
		return run
	}
	zips, err := exportFiles(params.Source, uploadsGlob)
	if err != nil {
		run.Fail(importutil.FailedFileUnreadable, "", importutil.SafeErrorReason(err))
		return run
	}
	if params.JobID != "" {
		run.batchID = &params.JobID
	}
	for zipIdx, z := range zips {
		if ctx.Err() != nil {
			break
		}
		run.importArchive(ctx, zipIdx+1, z)
	}
	// Retain the compression policy and refresh successfully written historical days.
	if ctx.Err() == nil {
		if err := run.window.refresh(ctx, params.DB); err != nil {
			slog.Warn("garmin monitoring fit: daily refresh failed", "module", "monitoring", "reason", importutil.LogReason(err))
			run.Fail(importutil.FailedProcessing, "", importutil.SafeErrorReason(err))
		}
	}
	slog.Info("garmin monitoring fit: import done", "imported", run.Imported, "fit_errors", run.failed)
	return run
}

func (r *monitoringImport) importArchive(ctx context.Context, archive int, name string) {
	if ctx.Err() != nil {
		return
	}
	zr, err := OpenExportZIP(r.params.Source, name)
	if err != nil {
		r.Fail(importutil.FailedFileUnreadable, name, fmt.Sprintf("monitoring file %d (zip): %s", archive, importutil.SafeErrorReason(err)))
		slog.Warn("garmin monitoring fit: cannot open zip", "module", "monitoring", "zip_index", archive, "format", "zip", "reason", importutil.LogReason(err))
		return
	}
	defer zr.Close()
	history := monitoringArchiveHistory{size: zr.info.Size()}
	defer func() { history.finish(ctx) }()
	entry := 0
	fail := func(reason, name string, err error) {
		slog.Warn("garmin monitoring fit: process failed", "module", "monitoring", "file_index", archive, "row", entry, "format", "fit", "reason", importutil.LogReason(err))
		r.Fail(reason, name, fmt.Sprintf("monitoring file %d row %d (fit): %s", archive, entry, importutil.SafeErrorReason(err)))
		r.failed++
	}
	// A failed operation may have its own timeout. Only cancellation of the
	// import itself interrupts the archive and overrides earlier partial success.
	interrupted := func() bool {
		if err := ctx.Err(); err != nil {
			history.interrupted = err
			return true
		}
		return false
	}
	for index, f := range zr.File {
		if interrupted() {
			return
		}
		history.refresh(ctx)
		if !strings.HasSuffix(strings.ToLower(f.Name), ".fit") {
			continue
		}
		entry++
		probe, err := zr.probeContext(ctx, index)
		if err != nil {
			if interrupted() {
				return
			}
			fail(importutil.FailedFileUnreadable, f.Name, err)
			history.failed(err)
			continue
		}
		kind, err := probe.classify(nil)
		if err != nil && err != errLateFITID {
			fail(importutil.FailedFileUnreadable, f.Name, err)
			history.failed(err)
			if interrupted() {
				return
			}
			continue
		}
		importType, known := importTypeForFIT(kind)
		if err == nil && (!known || importType == model.ImportTypeActivity) {
			continue
		}
		if err == nil {
			r.progress()
		}
		if interrupted() {
			return
		}

		var tracker *database.ImportTracker
		begin := func() {
			if importType == model.ImportTypeMonitoring {
				history.begin(ctx, r)
			} else {
				tracker = r.newTracker(ctx, int64(f.UncompressedSize64), importType)
			}
		}
		// Classification from the prefix is enough to give a full-read failure its
		// correct history type; an unknown prefix must not invent a typed entry.
		if known {
			begin()
		}
		failed := func(reason string, err error) bool {
			fail(reason, f.Name, err)
			if tracker != nil {
				tracker.Error(context.WithoutCancel(ctx), err)
			} else if known && importType == model.ImportTypeMonitoring {
				history.failed(err)
			}
			return interrupted()
		}
		data, err := readZipEntryContext(ctx, f)
		if err != nil {
			if failed(importutil.FailedFileUnreadable, err) {
				return
			}
			continue
		}
		ftype, err := probe.classify(data)
		if err != nil {
			if failed(importutil.FailedFileUnreadable, err) {
				return
			}
			continue
		}
		if !known {
			importType, known = importTypeForFIT(ftype)
			if !known || importType == model.ImportTypeActivity {
				continue
			}
			if interrupted() {
				return
			}
			begin()
		}
		if tracker != nil {
			hash := sha256.Sum256(data)
			tracker.SetFileHash(ctx, hex.EncodeToString(hash[:]))
		}
		created := true
		if ftype == fitFileTypeCourse {
			created, err = processCourseFITWithResult(ctx, r.params.DB, r.params.ShadowFS, data, r.params.UserID)
		} else {
			_, err = routeFITByType(ctx, r.params.DB, r.params.ShadowFS, data, r.params.UserID, ftype, &r.window)
		}
		if err != nil {
			if failed(importutil.FailedEntryNotSaved, err) {
				return
			}
			continue
		}
		if !created {
			r.Skipped++
			tracker.Skipped(context.WithoutCancel(ctx), "", nil)
		} else {
			r.Imported++
			if importType == model.ImportTypeMonitoring {
				history.imported++
			} else {
				tracker.Completed(context.WithoutCancel(ctx), "")
			}
		}
	}
	// No unfinished entry remains. A cancellation arriving after this point
	// must not turn a successfully completed archive into a failed one.
	history.complete = true
}

func (r *monitoringImport) newTracker(ctx context.Context, size int64, importType string) *database.ImportTracker {
	tracker := r.params.DB.NewImportTracker(ctx, r.params.UserID, "garmin", "", &size, r.batchID, importType)
	tracker.Processing(ctx)
	return tracker
}

// progress counts the files found by detection. Files whose type is only known
// after a full read are not part of that total. Every report updates the job,
// so there is at most one per second besides the first and the last.
func (r *monitoringImport) progress() {
	r.current++
	total := max(r.total, r.current)
	if r.params.OnProgress == nil || (r.current < total && time.Since(r.reported) < time.Second) {
		return
	}
	r.reported = time.Now()
	r.params.OnProgress(r.current, total, fmt.Sprintf("monitoring: %d/%d", r.current, total))
}

// monitoringHistoryRefresh keeps a running entry well inside the period after
// which stale entries are marked as timed out.
const monitoringHistoryRefresh = 5 * time.Minute

// monitoringArchiveHistory is the import history entry of one archive. It
// starts with the first sensor file, so archives without any leave no entry.
type monitoringArchiveHistory struct {
	tracker     *database.ImportTracker
	size        int64
	touched     time.Time
	imported    int
	first       error
	interrupted error // parent import canceled before all work completed
	complete    bool  // the import reached the end of the archive
}

func (h *monitoringArchiveHistory) begin(ctx context.Context, run *monitoringImport) {
	if h.tracker == nil {
		h.tracker = run.newTracker(ctx, h.size, model.ImportTypeMonitoring)
		h.touched = time.Now()
	}
}

func (h *monitoringArchiveHistory) refresh(ctx context.Context) {
	if h.tracker != nil && time.Since(h.touched) >= monitoringHistoryRefresh {
		h.tracker.Processing(ctx)
		h.touched = time.Now()
	}
}

func (h *monitoringArchiveHistory) failed(err error) {
	if h.first == nil {
		h.first = err
	}
}

func (h *monitoringArchiveHistory) finish(ctx context.Context) {
	if h.tracker == nil {
		return
	}
	done := context.WithoutCancel(ctx)
	switch {
	case h.interrupted != nil:
		h.tracker.Error(done, h.interrupted)
	case !h.complete:
		h.tracker.Error(done, ctx.Err())
	case h.imported == 0:
		h.tracker.Error(done, h.first)
	default:
		h.tracker.CompletedWithWarning(done, "", h.first)
	}
}

// Limit detection to a short prefix. An inconclusive prefix still qualifies
// for full decoding during import so late file IDs are supported.
const maxFITProbeBytes = 64 << 10

var errLateFITID = errors.New("incomplete FIT prefix")

// A readable file with an unknown type is distinct from a failed probe.
// Keep failures selectable so the full bounded read can report the entry.
func readFITFileTypeFromZipEntryContext(ctx context.Context, f *zip.File) (uint8, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if f.UncompressedSize64 > maxMonitoringFileBytes {
		return 0, errors.New("file too large")
	}
	rc, err := f.Open()
	if err != nil {
		return 0, err
	}
	defer rc.Close()
	prefix := &io.LimitedReader{R: monitoringContextReader{ctx, rc}, N: maxFITProbeBytes}
	kind, err := peekFITFileType(prefix)
	if ctx.Err() != nil {
		return 0, ctx.Err()
	}
	if err != nil {
		if prefix.N == 0 && f.UncompressedSize64 > maxFITProbeBytes {
			return 0, errLateFITID
		}
		if errors.Is(err, zip.ErrChecksum) || errors.Is(err, zip.ErrFormat) {
			return 0, err
		}
		return 0, errors.New("invalid format")
	}
	return kind, nil
}

// maxMonitoringFileBytes limits monitoring FIT entries to 500 MB to prevent OOM.
const maxMonitoringFileBytes = 500 << 20

// readZipEntry reads the full contents of a zip.File into a byte slice.
// L46: Size-limited to prevent OOM on unexpectedly large zip entries.
func readZipEntry(f *zip.File) ([]byte, error) {
	return readZipEntryContext(context.Background(), f)
}

type monitoringContextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r monitoringContextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(p)
}

func readZipEntryContext(ctx context.Context, f *zip.File) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if f.UncompressedSize64 > maxMonitoringFileBytes {
		return nil, errors.New("file too large")
	}
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	data, err := io.ReadAll(io.LimitReader(monitoringContextReader{ctx, rc}, maxMonitoringFileBytes+1))
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxMonitoringFileBytes {
		return nil, errors.New("file too large")
	}
	return data, nil
}

// The decoder handles short reads, developer fields and file IDs after other
// messages. Bound malformed streams and discard messages while probing them.
func peekFITFileType(r io.Reader) (uint8, error) {
	dec := decoder.New(io.LimitReader(r, maxMonitoringFileBytes),
		decoder.WithIgnoreChecksum(), decoder.WithBroadcastOnly(), decoder.WithNoComponentExpansion())
	id, err := dec.PeekFileId()
	if err != nil {
		return 0, err
	}
	if id.Type == typedef.FileInvalid {
		return 0, nil
	}
	return uint8(id.Type), nil
}

func readFITFileType(data []byte) uint8 {
	ft, _ := peekFITFileType(bytes.NewReader(data))
	return ft
}

// ReadFITFileType is the exported version of readFITFileType for use outside
// the garmin package (hotfolder, HTTP upload handler).
func ReadFITFileType(data []byte) uint8 {
	return readFITFileType(data)
}

// RouteFITByType routes a non-activity FIT file to the appropriate parser.
// Returns (true, nil) if handled, (false, nil) if the caller should handle it
// (e.g. as activity), or (true, err) on processing error.
func RouteFITByType(ctx context.Context, db *database.DB, fs shadowfs.ShadowFS, data []byte, userID string, ftype uint8) (handled bool, err error) {
	return routeFITByType(ctx, db, fs, data, userID, ftype, nil)
}

func routeFITByType(ctx context.Context, db *database.DB, fs shadowfs.ShadowFS, data []byte, userID string, ftype uint8, window *monitoringWindow) (bool, error) {
	switch ftype {
	case fitFileTypeMonitorMain:
		return true, processMonitorMainFIT(ctx, db, fs, data, userID)
	case fitFileTypeMetrics:
		return true, processMetricsFIT(ctx, db, fs, data, userID)
	case fitFileTypeMonitoringA, fitFileTypeMonitoringDaily, fitFileTypeMonitoringB:
		return true, processMonitoringBFIT(ctx, db, fs, data, userID, window)
	case fitFileTypeSleep:
		return true, processSleepFIT(ctx, db, fs, data, userID, window)
	case fitFileTypeSpO2:
		return true, processSpO2FIT(ctx, db, fs, data, userID)
	case fitFileTypeSport:
		return true, processSportFIT(ctx, db, fs, data, userID)
	case fitFileTypeWorkout:
		return true, processWorkoutFIT(ctx, db, fs, data, userID)
	case fitFileTypeCourse:
		return true, processCourseFIT(ctx, db, fs, data, userID)
	case fitFileTypeWeight:
		return true, processWeightFIT(ctx, db, fs, data, userID)
	case fitFileTypeSegment:
		return true, processSegmentFIT(ctx, db, fs, data, userID)
	case fitFileTypeActivity:
		return false, nil
	default:
		return false, nil
	}
}

// ProcessMonitoringFIT parses a monitoring FIT file and upserts the health data
// into the database. Returns nil if the file was processed successfully, or an
// error if the file type is not a supported type.
func ProcessMonitoringFIT(ctx context.Context, db *database.DB, fs shadowfs.ShadowFS, data []byte, userID string) error {
	ftype := readFITFileType(data)
	handled, err := RouteFITByType(ctx, db, fs, data, userID, ftype)
	if err != nil {
		return err
	}
	if !handled {
		return fmt.Errorf("unsupported monitoring FIT file type: %d", ftype)
	}
	return nil
}

func processMonitorMainFIT(ctx context.Context, db *database.DB, fs shadowfs.ShadowFS, data []byte, userID string) error {
	account, err := loadUserLocation(ctx, db, userID)
	if err != nil {
		return err
	}
	result := parseMonitorMainFIT(data, userID, account)
	if result == nil {
		return errors.New("invalid format")
	}

	// Store original FIT file in ShadowFS for GDPR export.
	// Derive timestamp from parsed data (HRVSnapshots preferred, else the resting heart rate).
	fileTS := time.Now().UTC()
	if len(result.HRVSnapshots) > 0 {
		fileTS = result.HRVSnapshots[0].MeasuredAtUTC
	} else {
		for _, reading := range result.RestingHR.Daily {
			fileTS = reading.TS
			break
		}
	}
	var writes fitWrites
	if err := storeHealthFIT(ctx, fs, data, userID, "monitor_main", fmt.Sprintf("monitor_main_%s.fit", fileTS.Format("20060102_150405")), fileTS); err != nil {
		return err
	}

	for i := range result.HRVSnapshots {
		snap := &result.HRVSnapshots[i]
		writes.record(db.UpsertHealthHRVSnapshot(ctx, snap))
	}
	if len(result.HRVNightValues) > 0 {
		writes.record(db.UpsertHealthHRVNightValuesBatch(ctx, userID, result.HRVNightValues))
	}
	result.RestingHR.store(ctx, db, userID, &writes)
	return writes.err()
}

func processMetricsFIT(ctx context.Context, db *database.DB, fs shadowfs.ShadowFS, data []byte, userID string) error {
	account, err := loadUserLocation(ctx, db, userID)
	if err != nil {
		return err
	}
	result := parseMetricsFIT(data, userID, account)
	if result == nil {
		return errors.New("invalid format")
	}

	// Store original FIT file in ShadowFS for GDPR export.
	fileTS := time.Now().UTC()
	if len(result.TrainingReadiness) > 0 {
		if cd, err := time.Parse("2006-01-02", result.TrainingReadiness[0].CalendarDate); err == nil {
			fileTS = cd
		}
	}
	var writes fitWrites
	if err := storeHealthFIT(ctx, fs, data, userID, "hrv_night", fmt.Sprintf("hrv_night_%s.fit", fileTS.Format("20060102_150405")), fileTS); err != nil {
		return err
	}
	for _, readiness := range result.TrainingReadiness {
		writes.record(db.UpsertHealthReadinessScore(ctx, readiness))
	}
	return writes.err()
}

// hrvStatusExtra holds the extra HRV-status fields stored in health_snapshots.extra_data.
// A value the device did not report is left out.
type hrvStatusExtra struct {
	WeeklyAvgMS            *float64 `json:"weekly_avg_ms,omitempty"`
	LastNightAvgMS         *float64 `json:"last_night_avg_ms,omitempty"`
	LastNight5MinHighMS    *float64 `json:"last_night_5min_high_ms,omitempty"`
	BaselineLowUpperMS     *float64 `json:"baseline_low_upper_ms,omitempty"`
	BaselineBalancedLowMS  *float64 `json:"baseline_balanced_lower_ms,omitempty"`
	BaselineBalancedHighMS *float64 `json:"baseline_balanced_upper_ms,omitempty"`
	Status                 string   `json:"hrv_status"`
}

// hrvMillis converts a scaled HRV field. Zero is not a measurement.
func hrvMillis(raw uint16) *float64 {
	if raw == basetype.Uint16Invalid || raw == 0 {
		return nil
	}
	return new(float64(raw) / 128)
}

// parseMonitorMainFIT decodes a Garmin monitoring FIT file (type 68) and extracts:
//   - hrv_status_summary (msg 370) → HRVSnapshots
//   - hrv_value (msg 371, SDK standard) → HRVNightValues (5-min RMSSD during sleep)
//   - MonitoringHrData (msg 211) → RestingHR
//
// Local days follow the offset in the file, else the account zone.
func parseMonitorMainFIT(data []byte, userID string, account *time.Location) *monitoringFITResult {
	result := &monitoringFITResult{}

	dec := decoder.New(bytes.NewReader(data), decoder.WithIgnoreChecksum())
	fit, err := dec.Decode()
	if err != nil {
		return nil
	}

	offsets := collectFITOffsets(fit.Messages)
	for i := range fit.Messages {
		msg := &fit.Messages[i]
		switch msg.Num {
		case 370: // hrv_status_summary
			hrv := mesgdef.NewHrvStatusSummary(msg)
			if hrv.Timestamp.IsZero() {
				continue
			}
			lastNight := hrvMillis(hrv.LastNightAverage)
			if lastNight == nil {
				continue
			}
			extra := hrvStatusExtra{
				WeeklyAvgMS:            hrvMillis(hrv.WeeklyAverage),
				LastNightAvgMS:         lastNight,
				LastNight5MinHighMS:    hrvMillis(hrv.LastNight5MinHigh),
				BaselineLowUpperMS:     hrvMillis(hrv.BaselineLowUpper),
				BaselineBalancedLowMS:  hrvMillis(hrv.BaselineBalancedLower),
				BaselineBalancedHighMS: hrvMillis(hrv.BaselineBalancedUpper),
				Status:                 hrvStatusString(hrv.Status),
			}

			extraJSON, _ := json.Marshal(extra)
			extraStr := string(extraJSON)

			tod := "morning"
			snap := model.HealthHRVSnapshot{
				Origin:        model.HealthOrigin{FITOffsetSeconds: offsets.seconds(hrv.Timestamp)},
				UserID:        userID,
				MeasuredAtUTC: hrv.Timestamp,
				RmssdMS:       lastNight,
				TimeOfDay:     &tod,
				SourceType:    "garmin_fit",
				ExtraData:     &extraStr,
			}
			result.HRVSnapshots = append(result.HRVSnapshots, snap)

		case typedef.MesgNumHrvValue: // 371 — SDK-standard 5-min HRV during sleep
			hrv := mesgdef.NewHrvValue(msg)
			if hrv.Timestamp.IsZero() || hrvMillis(hrv.Value) == nil {
				continue
			}
			result.HRVNightValues = append(result.HRVNightValues, model.HealthHRVNightValue{
				UserID:     userID,
				TS:         hrv.Timestamp,
				RmssdMS:    hrv.ValueScaled(),
				SourceType: "garmin_fit",
			})

		case typedef.MesgNumMonitoringHrData: // 211
			result.RestingHR.add(msg, offsets, account)
		}
	}

	setNightDays(result.HRVNightValues, offsets, account)
	return result
}

// nightGap separates two nights in one file.
const nightGap = 6 * time.Hour

// setNightDays files all values of a night under the day of its last value.
func setNightDays(values []model.HealthHRVNightValue, offsets fitOffsets, account *time.Location) {
	slices.SortStableFunc(values, func(a, b model.HealthHRVNightValue) int { return a.TS.Compare(b.TS) })
	for i := len(values) - 1; i >= 0; i-- {
		if i+1 < len(values) && values[i+1].TS.Sub(values[i].TS) < nightGap {
			values[i].CalendarDate = values[i+1].CalendarDate
			continue
		}
		values[i].CalendarDate = localDay(values[i].TS, offsets.at(values[i].TS), account)
	}
}

// parseMetricsFIT decodes a Garmin metrics FIT file (type 44) and extracts
// Training Readiness (msg 369). Local days follow the offset in the file, else
// the account zone.
func parseMetricsFIT(data []byte, userID string, account *time.Location) *monitoringFITResult {
	result := &monitoringFITResult{}

	dec := decoder.New(bytes.NewReader(data), decoder.WithIgnoreChecksum())
	fit, err := dec.Decode()
	if err != nil {
		return nil
	}

	offsets := collectFITOffsets(fit.Messages)
	for i := range fit.Messages {
		msg := &fit.Messages[i]
		ts := fitTimestamp(msg)
		if msg.Num != mesgNumReadiness || ts.IsZero() {
			continue
		}
		result.TrainingReadiness = append(result.TrainingReadiness, &model.HealthReadinessScore{
			Origin:                 model.HealthOrigin{ObservedAt: ts},
			UserID:                 userID,
			CalendarDate:           localDay(ts, offsets.at(ts), account),
			SourceType:             "garmin_fit",
			Score:                  sint16Field[int](msg, 0),
			SleepScore:             sint16Field[int](msg, 5),
			RecoveryTimeFactorPct:  sint16Field[float64](msg, 8),
			AcwrPct:                sint16Field[float64](msg, 10),
			StressHistoryFactorPct: sint16Field[float64](msg, 12),
			HRVFactorPct:           sint16Field[float64](msg, 14),
			SleepHistoryFactorPct:  sint16Field[float64](msg, 16),
		})
	}

	return result
}

// sint16Field reads a signed 16-bit field, nil if the device left it empty.
func sint16Field[T int | float64](msg *proto.Message, num byte) *T {
	v := msg.FieldValueByNum(num)
	if !v.Valid(basetype.Sint16) {
		return nil
	}
	return new(T(v.Int16()))
}

// hrvStatusString converts typedef.HrvStatus to a human-readable string.
func hrvStatusString(s typedef.HrvStatus) string {
	switch s {
	case typedef.HrvStatusPoor:
		return "poor"
	case typedef.HrvStatusLow:
		return "low"
	case typedef.HrvStatusUnbalanced:
		return "unbalanced"
	case typedef.HrvStatusBalanced:
		return "balanced"
	default:
		return "none"
	}
}

// MonitoringFITImporter is a standalone DataImporter that reads Garmin monitoring FIT files
// (HRV-Status, nächtliche HRV-Werte, Ruhepuls) from the UploadedFiles ZIPs.
// It was previously embedded in StepsImporter; splitting it out allows users to configure
// whether to import the large set of monitoring FITs independently from daily aggregates.
type MonitoringFITImporter struct{}

func (m *MonitoringFITImporter) Name() string { return "monitoring" }
func (m *MonitoringFITImporter) Description() string {
	return "Monitoring-Daten (HRV, Ruhepuls, SpO2) aus Garmin-Sensor-FITs"
}
func (m *MonitoringFITImporter) Priority() int { return 45 }

func (m *MonitoringFITImporter) Detect(src ExportSource) (bool, int, error) {
	return m.detect(context.Background(), src)
}

func (m *MonitoringFITImporter) detect(ctx context.Context, src ExportSource) (bool, int, error) {
	if err := ctx.Err(); err != nil {
		return false, 0, err
	}
	zips, err := exportFiles(src, uploadsGlob)
	if err != nil {
		return false, 0, err
	}
	inconclusive := false
	count := 0
	for _, z := range zips {
		if err := ctx.Err(); err != nil {
			return false, count, err
		}
		zr, err := OpenExportZIP(src, z)
		if err != nil {
			continue
		}
		for index, f := range zr.File {
			if err := ctx.Err(); err != nil {
				zr.Close()
				return false, count, err
			}
			if !strings.HasSuffix(strings.ToLower(f.Name), ".fit") {
				continue
			}
			probe, err := zr.probeContext(ctx, index)
			if err != nil {
				zr.Close()
				return false, count, err
			}
			kind, err := probe.classify(nil)
			if err == errLateFITID {
				inconclusive = true
			}
			importType, known := importTypeForFIT(kind)
			if err == nil && known && importType != model.ImportTypeActivity {
				count++
			}
		}
		zr.Close()
	}
	return count > 0 || inconclusive, count, nil
}

func (m *MonitoringFITImporter) Import(ctx context.Context, params ImportParams) (*ImportResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	total := 0
	if params.OnProgress != nil {
		var err error
		_, total, err = m.detect(ctx, params.Source)
		if err != nil {
			return nil, err
		}
	}
	run := runMonitoringFITs(ctx, params, total)
	return &run.ImportResult, ctx.Err()
}

// ImportTypeForFITType maps a FIT file_id type code to the corresponding
// import_log import_type value. Used by callers of RouteFITByType (upload,
// hotfolder, import_url) to refine the tracker's type after the actual FIT
// type is known. Unknown / non-routed types fall back to "monitoring" with
// a warning so future FIT types surface in logs.
func ImportTypeForFITType(ftype uint8) string {
	importType, known := importTypeForFIT(ftype)
	if !known {
		slog.Warn("ImportTypeForFITType: unknown FIT type, falling back to monitoring",
			"ftype", ftype)
		return model.ImportTypeMonitoring
	}
	return importType
}

// importTypeForFIT reports the import type of every FIT type Skadia reads.
func importTypeForFIT(ftype uint8) (importType string, known bool) {
	switch ftype {
	case fitFileTypeActivity:
		return model.ImportTypeActivity, true
	case fitFileTypeWorkout:
		return model.ImportTypeWorkout, true
	case fitFileTypeCourse:
		return model.ImportTypeRoute, true
	case fitFileTypeSegment:
		return model.ImportTypeSegment, true
	// Sport profile FITs (type 3) are intentionally bucketed as "monitoring" to match
	// Garmin Connect export grouping — they are config blobs, not measurement data,
	// but the user-facing import history groups them with health uploads.
	case fitFileTypeWeight,
		fitFileTypeMonitoringA, fitFileTypeMonitoringDaily, fitFileTypeMonitoringB,
		fitFileTypeSleep, fitFileTypeSpO2, fitFileTypeMonitorMain,
		fitFileTypeMetrics, fitFileTypeSport:
		return model.ImportTypeMonitoring, true
	}
	return "", false
}

// fitWrites collects the outcome of the independent writes of one file. A
// failed one does not stop the others.
type fitWrites struct {
	stored bool
	failed error // the first failure, or a later interruption
}

func (w *fitWrites) record(err error) {
	if err == nil {
		w.stored = true
	} else if w.failed == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		w.failed = err
	}
}

// err distinguishes a file of which a part was stored from a failed one.
func (w *fitWrites) err() error {
	if w.failed != nil && w.stored {
		return importdiag.SomeRecordsFailed(w.failed)
	}
	return w.failed
}

// monitoringWindow covers only successfully committed sample batches.
type monitoringWindow struct{ first, last time.Time }

func (w *monitoringWindow) include(samples []model.MonitoringSample) {
	if w == nil {
		return
	}
	for _, sample := range samples {
		if w.first.IsZero() || sample.TS.Before(w.first) {
			w.first = sample.TS
		}
		if sample.TS.After(w.last) {
			w.last = sample.TS
		}
	}
}

func (w monitoringWindow) refresh(ctx context.Context, db *database.DB) error {
	if w.first.IsZero() {
		return nil
	}
	// Serialize overlapping refreshes across processes. The procedure runs
	// outside a transaction, so hold the lock on the calling connection.
	conn, err := db.Pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		var unlocked bool
		if err := conn.QueryRow(cleanup, "SELECT pg_advisory_unlock(hashtextextended('health_monitoring_daily', 0))").Scan(&unlocked); err != nil || !unlocked {
			_ = conn.Conn().Close(cleanup)
		}
	}()
	if _, err := conn.Exec(ctx, "SELECT pg_advisory_lock(hashtextextended('health_monitoring_daily', 0))"); err != nil {
		return err
	}
	_, err = conn.Exec(ctx, "CALL refresh_continuous_aggregate('health_monitoring_daily', $1::timestamptz, $2::timestamptz)",
		w.first.UTC().Truncate(24*time.Hour), w.last.UTC().Truncate(24*time.Hour).Add(24*time.Hour))
	return err
}
