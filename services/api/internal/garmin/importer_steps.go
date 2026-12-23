package garmin

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"log/slog"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/skadia-app/skadia/services/api/internal/importdiag"
	"github.com/skadia-app/skadia/services/api/internal/importutil"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

// StepsImporter reads daily wellness / step data from the Garmin UDS (User Daily Summary) files.
//
// Real Garmin export structure:
//
//	DI_CONNECT/DI-Connect-Aggregator/UDSFile_<from>_<to>.json
//	  Each file is a JSON array of UDS records.
//
// Also imports: sleep, HRV snapshots, weight, blood pressure, training readiness, training load.
type StepsImporter struct{}

func (s *StepsImporter) Name() string { return "health" }
func (s *StepsImporter) Description() string {
	return "Gesundheitsdaten (Schritte, Schlaf, Gewicht, Trainingsstatus)"
}
func (s *StepsImporter) Priority() int { return 40 }

const (
	udsGlob       = "DI-Connect-Aggregator/UDSFile_*.json"
	sleepGlob     = "DI-Connect-Wellness/*_sleepData.json"
	wellnessGlob  = "DI-Connect-Wellness/*_wellnessActivities.json"
	weightGlob    = "DI-Connect-Wellness/*_userBioMetrics.json"
	pressureGlob  = "DI-Connect-Wellness/BloodPressureFile_*.json"
	readinessGlob = "DI-Connect-Metrics/TrainingReadinessDTO_*.json"
	loadGlob      = "DI-Connect-Metrics/MetricsAcuteTrainingLoad_*.json"
	ageGlob       = "DI-Connect-Wellness/*_fitnessAgeData.json"
	uploadsGlob   = "DI-Connect-Uploaded-Files/UploadedFiles_*.zip"
)

// Accept both the enclosing DI_CONNECT directory and its extracted contents.
// Use the same search for detection and import so partial archives work too.
func exportFiles(src ExportSource, pattern string) ([]string, error) {
	var all []string
	for _, prefix := range []string{"DI_CONNECT/", ""} {
		files, err := src.FindFiles(prefix + pattern)
		if err != nil {
			return nil, err
		}
		all = append(all, files...)
	}
	return all, nil
}

func (s *StepsImporter) Detect(src ExportSource) (bool, int, error) {
	available, total := false, 0
	for _, pattern := range []string{
		udsGlob, sleepGlob, wellnessGlob, weightGlob, pressureGlob,
		readinessGlob, loadGlob, ageGlob,
	} {
		files, err := exportFiles(src, pattern)
		if err != nil {
			return false, 0, err
		}
		for _, file := range files {
			available = true
			var records []json.RawMessage
			if src.ReadJSON(file, &records) == nil {
				total += len(records)
			}
		}
	}
	return available, total, nil
}

// parseBodyBattery extracts min/max values from Garmin's bodyBattery JSON field.
//
// Garmin exports use the bodyBatteryStatList format (since ~2023):
//
//	{bodyBatteryStatList: [{bodyBatteryStatType: "HIGHEST"|"LOWEST", statsValue: 68}, ...]}
//
// Older exports used bodyBatteryValuesArray — no longer present in modern exports.
func parseBodyBattery(raw json.RawMessage) (min, max *int) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var obj struct {
		BodyBatteryStatList []struct {
			StatType   string `json:"bodyBatteryStatType"`
			StatsValue int    `json:"statsValue"`
		} `json:"bodyBatteryStatList"`
	}
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, nil
	}
	var minVal, maxVal *int
	for _, entry := range obj.BodyBatteryStatList {
		v := entry.StatsValue
		switch entry.StatType {
		case "HIGHEST":
			cp := v
			maxVal = &cp
		case "LOWEST":
			cp := v
			minVal = &cp
		}
	}
	return minVal, maxVal
}

// --- JSON record types ---

// garminUDSRecord matches UDSFile_*.json items.
type garminUDSRecord struct {
	CalendarDate               string          `json:"calendarDate"`
	IncludesWellnessData       *bool           `json:"includesWellnessData"`
	TotalSteps                 *int            `json:"totalSteps"`
	DailyStepGoal              *int            `json:"dailyStepGoal"`
	CurrentDayRestingHeartRate *int            `json:"currentDayRestingHeartRate"` // Daily resting HR for this calendar date
	RestingHeartRate           *int            `json:"restingHeartRate"`           // Platform 7-day rolling mean (reference only)
	MinHeartRate               *int            `json:"minHeartRate"`
	MaxHeartRate               *int            `json:"maxHeartRate"`
	TotalKilocalories          *float64        `json:"totalKilocalories"`
	ActiveKilocalories         *float64        `json:"activeKilocalories"`
	BmrKilocalories            *float64        `json:"bmrKilocalories"`
	TotalDistanceMeters        *float64        `json:"totalDistanceMeters"`
	HighlyActiveSeconds        *int            `json:"highlyActiveSeconds"`
	ActiveSeconds              *int            `json:"activeSeconds"`
	AllDayStress               json.RawMessage `json:"allDayStress"`
	BodyBattery                json.RawMessage `json:"bodyBattery"`
	Hydration                  json.RawMessage `json:"hydration"`
}

// garminSleepRecord matches *_sleepData.json items.
type garminSleepRecord struct {
	CalendarDate           string            `json:"calendarDate"`
	SleepStartTimestampGMT string            `json:"sleepStartTimestampGMT"`
	SleepEndTimestampGMT   string            `json:"sleepEndTimestampGMT"`
	DeepSleepSeconds       *int              `json:"deepSleepSeconds"`
	LightSleepSeconds      *int              `json:"lightSleepSeconds"`
	RemSleepSeconds        *int              `json:"remSleepSeconds"`
	AwakeSleepSeconds      *int              `json:"awakeSleepSeconds"`
	AverageRespiration     *float64          `json:"averageRespiration"`
	AwakeCount             *int              `json:"awakeCount"`
	AvgSleepStress         *float64          `json:"avgSleepStress"`
	RestlessMomentCount    *int              `json:"restlessMomentCount"`
	SleepScores            garminSleepScores `json:"sleepScores"`
}

// garminSleepScores holds the scores of a night. Scores in an unknown form are
// left out and do not discard the night.
type garminSleepScores struct {
	OverallScore           *int   `json:"overallScore"`
	QualityScore           *int   `json:"qualityScore"`
	DurationScore          *int   `json:"durationScore"`
	DeepScore              *int   `json:"deepScore"`
	RemScore               *int   `json:"remScore"`
	LightScore             *int16 `json:"lightScore"`
	AwakeTimeScore         *int16 `json:"awakeTimeScore"`
	AwakeningsCountScore   *int16 `json:"awakeningsCountScore"`
	CombinedAwakeScore     *int16 `json:"combinedAwakeScore"`
	RestfulnessScore       *int16 `json:"restfulnessScore"`
	SleepRestlessnessScore *int16 `json:"sleepRestlessnessScore"`
	InterruptionsScore     *int16 `json:"interruptionsScore"`
	RecoveryScore          *int16 `json:"recoveryScore"`
}

func (scores *garminSleepScores) UnmarshalJSON(raw []byte) error {
	type plain garminSleepScores
	var parsed plain
	if json.Unmarshal(raw, &parsed) == nil {
		*scores = garminSleepScores(parsed)
	}
	return nil
}

func (scores garminSleepScores) apply(sleep *model.HealthSleep) {
	sleep.ScoreOverall = scores.OverallScore
	sleep.ScoreQuality = scores.QualityScore
	sleep.ScoreDuration = scores.DurationScore
	sleep.ScoreDeep = scores.DeepScore
	sleep.ScoreRem = scores.RemScore
	sleep.ScoreLight = scores.LightScore
	sleep.ScoreAwakeTime = scores.AwakeTimeScore
	sleep.ScoreAwakenings = scores.AwakeningsCountScore
	sleep.ScoreCombinedAwake = scores.CombinedAwakeScore
	// The restfulness score has the scale of FIT message 346 field 10.
	sleep.ScoreRestlessness = cmp.Or(scores.RestfulnessScore, scores.SleepRestlessnessScore)
	sleep.ScoreInterruptions = scores.InterruptionsScore
	sleep.ScoreRecovery = scores.RecoveryScore
}

// garminWellnessActivity matches *_wellnessActivities.json items (Health Snapshot feature).
type garminWellnessActivity struct {
	ActivityName          string `json:"activityName"`
	WellnessActivityType  string `json:"wellnessActivityType"`
	StartTimestampGMT     string `json:"startTimestampGMT"`
	SnapshotTimeOfDayType string `json:"snapshotTimeOfDayType"`
	SummaryTypeDataList   []struct {
		SummaryType string  `json:"summaryType"`
		AvgValue    float64 `json:"avgValue"`
	} `json:"summaryTypeDataList"`
}

// garminBioMetrics matches *_userBioMetrics.json items.
type garminBioMetrics struct {
	Weight *garminWeight `json:"weight"`
}

type garminWeight struct {
	Weight       float64         `json:"weight"`
	BMI          float64         `json:"bmi"`
	BodyFat      float64         `json:"bodyFat"`
	TimestampGMT json.RawMessage `json:"timestampGMT"`
	Date         json.RawMessage `json:"date"`
	SourceType   string          `json:"sourceType"`
}

// garminBloodPressure matches BloodPressureFile_*.json items.
type garminBloodPressure struct {
	BloodPressure *struct {
		Systolic  int `json:"systolic"`
		Diastolic int `json:"diastolic"`
	} `json:"bloodPressure"`
	MetaData *struct {
		CalendarDate            json.RawMessage `json:"calendarDate"` // [year, month, day, hour, min, sec] in local time
		MeasurementTimestampGMT json.RawMessage `json:"measurementTimestampGMT"`
	} `json:"metaData"`
}

// garminTrainingReadiness matches TrainingReadinessDTO_*.json items.
type garminTrainingReadiness struct {
	CalendarDate               json.RawMessage `json:"calendarDate"`
	Timestamp                  json.RawMessage `json:"timestamp"`
	TimestampLocal             json.RawMessage `json:"timestampLocal"`
	Score                      *int            `json:"score"`
	Level                      *string         `json:"level"`
	SleepScore                 *int            `json:"sleepScore"`
	RecoveryTime               *int            `json:"recoveryTime"`
	AcwrFactorPercent          *float64        `json:"acwrFactorPercent"`
	StressHistoryFactorPercent *float64        `json:"stressHistoryFactorPercent"`
	HRVFactorPercent           *float64        `json:"hrvFactorPercent"`
	SleepHistoryFactorPercent  *float64        `json:"sleepHistoryFactorPercent"`
	RecoveryTimeFactorPercent  *float64        `json:"recoveryTimeFactorPercent"`
	HRVWeeklyAverage           *float64        `json:"hrvWeeklyAverage"`
}

// garminTrainingLoad matches MetricsAcuteTrainingLoad_*.json items.
type garminTrainingLoad struct {
	CalendarDate             json.RawMessage `json:"calendarDate"`
	Timestamp                json.RawMessage `json:"timestamp"`
	AcwrPercent              *float64        `json:"acwrPercent"`
	AcwrStatus               *string         `json:"acwrStatus"`
	DailyTrainingLoadAcute   *float64        `json:"dailyTrainingLoadAcute"`
	DailyTrainingLoadChronic *float64        `json:"dailyTrainingLoadChronic"`
}

// garminFitnessAge matches DI-Connect-Wellness/*_fitnessAgeData.json items.
type garminFitnessAge struct {
	AsOfDateGmt   string  `json:"asOfDateGmt"`   // "2026-03-01T00:00:00.0"
	CurrentBioAge float64 `json:"currentBioAge"` // fitness age in years
}

type healthPosition struct {
	file, record int
	name         string // base name of the export file
}

// ordered describes a record that several files or lines can repeat for one
// day. Without a time of its own the last one in the export counts.
func (pos healthPosition) ordered(state string, observed time.Time) model.HealthOrigin {
	origin := model.HealthOrigin{ObservedAt: observed, ExportState: state}
	if observed.IsZero() {
		origin.ExportFile, origin.ExportRecord = pos.name, pos.record
	}
	return origin
}

// readRawRecords reads one export file as raw array elements, so a malformed
// record cannot discard unrelated measurements in the same file. A failure is
// reported in result.
func readRawRecords(src ExportSource, fileIdx int, file, category string, result *ImportResult) ([]json.RawMessage, error) {
	var rows []json.RawMessage
	if err := src.ReadJSON(file, &rows); err != nil {
		reason := importutil.SafeErrorReason(err)
		slog.Warn("garmin health: cannot read file", "module", "health", "category", category, "file_index", fileIdx+1, "format", "json", "reason", importutil.LogReason(err))
		result.Fail(importutil.FailedFileUnreadable, file, fmt.Sprintf("health %s file %d (json): %s", category, fileIdx+1, reason))
		return nil, errors.New(reason)
	}
	return rows, nil
}

// readJSONFiles yields the records of all files that match glob, one file at a
// time, with one-based source positions for diagnostics.
func readJSONFiles[T any](ctx context.Context, src ExportSource, glob, category string, result *ImportResult) iter.Seq2[healthPosition, T] {
	return func(yield func(healthPosition, T) bool) {
		files, err := exportFiles(src, glob)
		if err != nil {
			result.Errors = append(result.Errors, fmt.Sprintf("health %s: %s", category, importutil.SafeErrorReason(err)))
			return
		}
		for fileIdx, f := range files {
			if ctx.Err() != nil {
				return
			}
			rows, err := readRawRecords(src, fileIdx, f, category, result)
			if err != nil {
				continue
			}
			for i, raw := range rows {
				if ctx.Err() != nil {
					return
				}
				pos := healthPosition{fileIdx + 1, i + 1, path.Base(f)}
				var record T
				if err := json.Unmarshal(raw, &record); err != nil {
					pos.unreadable(result, category, err)
					continue
				}
				if !yield(pos, record) {
					return
				}
			}
		}
	}
}

// fail records an entry that was not saved. name is its date for the account.
func (pos healthPosition) fail(result *ImportResult, category, name string, err error) {
	pos.add(result, importutil.FailedEntryNotSaved, category, "", name, importutil.SafeErrorReason(err), importutil.LogReason(err))
}

// unreadable records an entry whose format is not the expected one.
func (pos healthPosition) unreadable(result *ImportResult, category string, err error) {
	pos.add(result, importutil.FailedEntryInvalid, category, "", "", importutil.SafeErrorReason(err), importutil.LogReason(err))
}

// report records an entry with an unreadable field.
func (pos healthPosition) report(result *ImportResult, category, field, name, reason string) {
	pos.add(result, importutil.FailedEntryInvalid, category, field, name, reason, reason)
}

func (pos healthPosition) add(result *ImportResult, failure, category, field, name, reason, logReason string) {
	slog.Warn("garmin health: record failed", "module", "health", "category", category, "file_index", pos.file, "record", pos.record, "field", field, "reason", logReason)
	if field != "" {
		field = " (" + field + ")"
	}
	result.Fail(failure, name, fmt.Sprintf("health %s file %d record %d%s: %s", category, pos.file, pos.record, field, reason))
}

// exportState returns the latest data day in all health files of the export. A
// newer export replaces the values of an older one, whatever the import order.
// Days after the import are planning data and do not count. Instants count for
// their day in the zone of now, so that a day still running stays the last one.
func exportState(ctx context.Context, src ExportSource, now time.Time) string {
	type record struct {
		CalendarDate      json.RawMessage `json:"calendarDate"`
		StartTimestampGMT json.RawMessage `json:"startTimestampGMT"`
		AsOfDateGMT       json.RawMessage `json:"asOfDateGmt"`
		Weight            *garminWeight   `json:"weight"`
		MetaData          *struct {
			CalendarDate json.RawMessage `json:"calendarDate"`
		} `json:"metaData"`
	}
	calendar := func(r record) string { return exportCalendarDay(r.CalendarDate) }
	days := map[string]func(record) string{
		udsGlob: calendar, sleepGlob: calendar, readinessGlob: calendar, loadGlob: calendar,
		wellnessGlob: func(r record) string { return exportDay(r.StartTimestampGMT, now.Location()) },
		ageGlob:      func(r record) string { return exportDay(r.AsOfDateGMT, now.Location()) },
		weightGlob: func(r record) string {
			if r.Weight == nil {
				return ""
			}
			m, err := r.Weight.measurement(now.Location())
			if err != nil {
				return ""
			}
			return m.instant.In(now.Location()).Format(time.DateOnly)
		},
		pressureGlob: func(r record) string {
			if r.MetaData == nil {
				return ""
			}
			return exportCalendarDay(r.MetaData.CalendarDate)
		},
	}
	today, latest := now.Format(time.DateOnly), ""
	for glob, dayOf := range days {
		files, err := exportFiles(src, glob)
		if err != nil {
			continue // The import of this file type reports it.
		}
		for _, file := range files {
			var rows []json.RawMessage
			if ctx.Err() != nil || src.ReadJSON(file, &rows) != nil {
				continue
			}
			for _, raw := range rows {
				var r record
				if json.Unmarshal(raw, &r) != nil {
					continue
				}
				if day := dayOf(r); day <= today && day > latest {
					latest = day
				}
			}
		}
	}
	return latest
}

func (s *StepsImporter) Import(ctx context.Context, params ImportParams) (*ImportResult, error) {
	result := &ImportResult{}
	account, err := loadUserLocation(ctx, params.DB, params.UserID)
	if err != nil {
		return nil, err
	}
	state := exportState(ctx, params.Source, time.Now().In(account))

	result.Imported += s.importUDS(ctx, params, state, result)
	result.Imported += s.importSleep(ctx, params, state, result)
	result.Imported += s.importHRV(ctx, params, state, result)
	result.Imported += s.importWeight(ctx, params, state, account, result)
	result.Imported += s.importBloodPressure(ctx, params, state, account, result)
	result.Imported += s.importTrainingReadiness(ctx, params, state, account, result)
	result.Imported += s.importTrainingLoad(ctx, params, state, result)
	result.Imported += s.importFitnessAge(ctx, params, state, result)

	// Monitoring FIT files (HRV, Ruhepuls) sind jetzt im separaten MonitoringFITImporter.

	return result, ctx.Err()
}

func validBPM(v *int) *int {
	if v == nil || !validRestingHR(*v) {
		return nil
	}
	return v
}

// summary converts the daily record of the export.
func (rec *garminUDSRecord) summary(userID, state string) *model.HealthDailySummary {
	bbMin, bbMax := parseBodyBattery(rec.BodyBattery)
	hydrationML, hydrationGoalML := parseHydration(rec.Hydration)
	origin := model.HealthOrigin{ExportState: state}
	if state != "" && rec.CalendarDate >= state {
		origin.Provisional = []string{"resting_heart_rate", "resting_heart_rate_7d_avg"}
	}
	return &model.HealthDailySummary{
		Origin:                origin,
		UserID:                userID,
		CalendarDate:          rec.CalendarDate,
		TotalSteps:            rec.TotalSteps,
		StepGoal:              rec.DailyStepGoal,
		RestingHeartRate:      validBPM(rec.CurrentDayRestingHeartRate),
		RestingHeartRate7dAvg: validBPM(rec.RestingHeartRate),
		MinHeartRate:          rec.MinHeartRate,
		MaxHeartRate:          rec.MaxHeartRate,
		TotalCalories:         rec.TotalKilocalories,
		ActiveCalories:        rec.ActiveKilocalories,
		BmrCalories:           rec.BmrKilocalories,
		TotalDistanceM:        rec.TotalDistanceMeters,
		HighlyActiveSeconds:   rec.HighlyActiveSeconds,
		ActiveSeconds:         rec.ActiveSeconds,
		StressAvg:             parseStressAverage(rec.AllDayStress),
		BodyBatteryMin:        bbMin,
		BodyBatteryMax:        bbMax,
		HydrationML:           hydrationML,
		HydrationGoalML:       hydrationGoalML,
		SourceType:            "garmin",
	}
}

// hasReadings reports whether the day has a value that was measured or entered.
// Goals and the basal metabolic rate exist without either.
func hasReadings(s *model.HealthDailySummary) bool {
	for _, v := range []*int{s.TotalSteps, s.RestingHeartRate, s.RestingHeartRate7dAvg, s.MinHeartRate, s.MaxHeartRate, s.HighlyActiveSeconds, s.ActiveSeconds, s.BodyBatteryMin, s.BodyBatteryMax} {
		if v != nil && *v > 0 {
			return true
		}
	}
	for _, v := range []*float64{s.ActiveCalories, s.TotalDistanceM, s.StressAvg, s.HydrationML} {
		if v != nil && *v > 0 {
			return true
		}
	}
	return false
}

func parseStressAverage(raw json.RawMessage) *float64 {
	var allDayStress struct {
		AggregatorList []struct {
			Type               string  `json:"type"`
			AverageStressLevel float64 `json:"averageStressLevel"`
		} `json:"aggregatorList"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &allDayStress) != nil {
		return nil
	}
	for _, agg := range allDayStress.AggregatorList {
		if agg.Type == "TOTAL" {
			return &agg.AverageStressLevel
		}
	}
	return nil
}

// parseHydration returns the amount of the day and its goal. Zero means unknown.
func parseHydration(raw json.RawMessage) (amountML, goalML *float64) {
	var hydration struct {
		ValueInML    *float64 `json:"valueInML"`
		GoalInML     *float64 `json:"goalInML"`
		BaseGoalInML *float64 `json:"baseGoalInML"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &hydration) != nil {
		return nil, nil
	}
	positive := func(v *float64) *float64 {
		if v == nil || *v <= 0 {
			return nil
		}
		return v
	}
	return positive(hydration.ValueInML), cmp.Or(positive(hydration.GoalInML), positive(hydration.BaseGoalInML))
}

func (s *StepsImporter) importUDS(ctx context.Context, params ImportParams, state string, result *ImportResult) int {
	files, err := exportFiles(params.Source, udsGlob)
	if err != nil {
		result.Errors = append(result.Errors, "health uds: "+importutil.SafeErrorReason(err))
		return 0
	}
	total := 0

	var batchIDPtr *string
	if params.JobID != "" {
		batchIDPtr = &params.JobID
	}

	for fileIdx, f := range files {
		if ctx.Err() != nil {
			break
		}
		tracker := params.DB.NewImportTracker(ctx, params.UserID, "garmin", "", nil, batchIDPtr, model.ImportTypeMonitoring)
		tracker.Processing(ctx)

		rows, err := readRawRecords(params.Source, fileIdx, f, "uds", result)
		if err != nil {
			tracker.Error(ctx, err)
			continue
		}

		fileImported := 0
		var failure error
		for recIdx, raw := range rows {
			if err := ctx.Err(); err != nil {
				failure = err
				break
			}
			pos := healthPosition{fileIdx + 1, recIdx + 1, path.Base(f)}
			var rec garminUDSRecord
			if err := json.Unmarshal(raw, &rec); err != nil {
				failure = err
				pos.unreadable(result, "uds", err)
				continue
			}
			if rec.CalendarDate == "" {
				failure = errors.New("invalid format")
				pos.report(result, "uds", "", "", failure.Error())
				continue
			}
			summary := rec.summary(params.UserID, state)
			if rec.IncludesWellnessData != nil && !*rec.IncludesWellnessData && !hasReadings(summary) {
				continue // A placeholder day.
			}

			if err := params.DB.UpsertHealthDailySummary(ctx, summary); err != nil {
				failure = err
				pos.fail(result, "uds", rec.CalendarDate, err)
				continue
			}
			fileImported++
		}

		total += fileImported
		switch {
		case failure == nil && fileImported == 0:
			tracker.Skipped(ctx, "no wellness data", nil)
		case failure == nil:
			tracker.Completed(ctx, "")
		case fileImported == 0:
			tracker.Error(ctx, failure)
		default:
			tracker.Error(ctx, importdiag.ErrSomeRecordsFailed)
		}
	}
	slog.Info("garmin health: imported daily summaries", "count", total)
	return total
}

func (s *StepsImporter) importSleep(ctx context.Context, params ImportParams, state string, result *ImportResult) int {
	records := readJSONFiles[garminSleepRecord](ctx, params.Source, sleepGlob, "sleep", result)
	type night struct {
		pos   healthPosition
		sleep *model.HealthSleep
	}
	var nights []night
	for pos, rec := range records {
		if rec.SleepStartTimestampGMT == "" {
			continue
		}

		startUTC, err := parseGarminTime(rec.SleepStartTimestampGMT)
		if err != nil {
			pos.report(result, "sleep", "sleep_start", rec.CalendarDate, "invalid timestamp format")
			continue
		}
		endUTC, err := parseGarminTime(rec.SleepEndTimestampGMT)
		if err != nil {
			pos.report(result, "sleep", "sleep_end", rec.CalendarDate, "invalid timestamp format")
			continue
		}

		sleep := &model.HealthSleep{
			Origin:          model.HealthOrigin{ExportState: state},
			UserID:          params.UserID,
			CalendarDate:    rec.CalendarDate,
			SleepStartUTC:   &startUTC,
			SleepEndUTC:     &endUTC,
			DeepSeconds:     rec.DeepSleepSeconds,
			LightSeconds:    rec.LightSleepSeconds,
			RemSeconds:      rec.RemSleepSeconds,
			AwakeSeconds:    rec.AwakeSleepSeconds,
			RespirationAvg:  rec.AverageRespiration,
			AwakeCount:      rec.AwakeCount,
			AvgSleepStress:  rec.AvgSleepStress,
			RestlessMoments: rec.RestlessMomentCount,
			SourceType:      "garmin",
		}
		rec.SleepScores.apply(sleep)

		nights = append(nights, night{pos, sleep})
	}
	// Device files may have stored a night under the day before. The latest
	// night first collects its row before the night of that day needs the
	// place, and the longest sleep of a day first keeps its device scores.
	slices.SortStableFunc(nights, func(a, b night) int {
		length := func(s *model.HealthSleep) time.Duration { return s.SleepEndUTC.Sub(*s.SleepStartUTC) }
		return cmp.Or(cmp.Compare(b.sleep.CalendarDate, a.sleep.CalendarDate), cmp.Compare(length(b.sleep), length(a.sleep)))
	})
	total := 0
	for _, n := range nights {
		if ctx.Err() != nil {
			break
		}
		if err := params.DB.UpsertHealthSleep(ctx, n.sleep); err != nil {
			n.pos.fail(result, "sleep", n.sleep.CalendarDate, err)
			continue
		}
		total++
	}
	slog.Info("garmin health: imported sleep records", "count", total)
	return total
}

func (s *StepsImporter) importHRV(ctx context.Context, params ImportParams, state string, result *ImportResult) int {
	records := readJSONFiles[garminWellnessActivity](ctx, params.Source, wellnessGlob, "hrv", result)
	total := 0
	for pos, rec := range records {
		if rec.WellnessActivityType != "HEALTH_MONITORING" {
			continue
		}

		measuredAt, err := parseGarminTime(rec.StartTimestampGMT)
		if err != nil {
			pos.report(result, "hrv", "start_time", rec.StartTimestampGMT, "invalid timestamp format")
			continue
		}

		var rmssd, sdrr *float64
		var heartRate, respiration, stressLevel, spo2 *int16
		for _, entry := range rec.SummaryTypeDataList {
			v := entry.AvgValue
			switch entry.SummaryType {
			case "RMSSD_HRV":
				rmssd = &v
			case "SDRR_HRV":
				sdrr = &v
			case "HEART_RATE":
				i := int16(v)
				heartRate = &i
			case "RESPIRATION":
				i := int16(v)
				respiration = &i
			case "STRESS":
				i := int16(v)
				stressLevel = &i
			case "SPO2":
				i := int16(v)
				spo2 = &i
			}
		}

		var timeOfDay *string
		if rec.SnapshotTimeOfDayType != "" {
			tod := strings.ToLower(rec.SnapshotTimeOfDayType)
			timeOfDay = &tod
		}

		var title *string
		if rec.ActivityName != "" {
			title = &rec.ActivityName
		}

		// Store health snapshot (all fields from Garmin Health Snapshot feature).
		if rmssd != nil || heartRate != nil {
			snap := &model.HealthHRVSnapshot{
				Origin:          model.HealthOrigin{ExportState: state},
				UserID:          params.UserID,
				MeasuredAtUTC:   measuredAt,
				RmssdMS:         rmssd,
				SdrrMS:          sdrr,
				AvgHeartRateBPM: heartRate,
				SpO2Pct:         spo2,
				RespirationBRPM: respiration,
				StressLevel:     stressLevel,
				Title:           title,
				TimeOfDay:       timeOfDay,
				SourceType:      "garmin",
			}
			if err := params.DB.UpsertHealthHRVSnapshot(ctx, snap); err != nil {
				pos.fail(result, "hrv", rec.StartTimestampGMT, err)
			} else {
				total++
			}
		}

		// Store stress snapshot from wellness monitoring.
		if stressLevel != nil {
			stressF := float64(*stressLevel)
			ss := &model.HealthStressSnapshot{
				Origin:        model.HealthOrigin{ExportState: state},
				UserID:        params.UserID,
				MeasuredAtUTC: measuredAt,
				StressLevel:   &stressF,
				SourceType:    "garmin",
			}
			if err := params.DB.UpsertHealthStressSnapshot(ctx, ss); err != nil {
				pos.fail(result, "stress", rec.StartTimestampGMT, err)
			}
		}

		// Store SpO2 snapshot from wellness monitoring.
		if spo2 != nil {
			spo2F := float64(*spo2)
			sp := &model.HealthSpO2Snapshot{
				Origin:        model.HealthOrigin{ExportState: state},
				UserID:        params.UserID,
				MeasuredAtUTC: measuredAt,
				SpO2Pct:       &spo2F,
				SourceType:    "garmin",
			}
			if err := params.DB.UpsertHealthSpO2Snapshot(ctx, sp); err != nil {
				pos.fail(result, "spo2", rec.StartTimestampGMT, err)
			}
		}
	}
	slog.Info("garmin health: imported HRV snapshots", "count", total)
	return total
}

func (s *StepsImporter) importWeight(ctx context.Context, params ImportParams, state string, loc *time.Location, result *ImportResult) int {
	records := readJSONFiles[garminBioMetrics](ctx, params.Source, weightGlob, "weight", result)
	total := 0
	for pos, rec := range records {
		if rec.Weight == nil || rec.Weight.Weight <= 0 {
			continue
		}
		// Skip profile setting snapshots; only import actual weight measurements.
		if strings.EqualFold(rec.Weight.SourceType, "USER_SETTING") {
			continue
		}

		measurement, err := rec.Weight.measurement(loc)
		if err != nil {
			pos.report(result, "weight", "measured_at", exportTimeText(rec.Weight.TimestampGMT), "invalid timestamp format")
			continue
		}
		entry := &model.HealthWeightEntry{
			Origin:        model.HealthOrigin{ExportState: state, MeasurementKey: measurement.key, LegacyAt: measurement.legacy},
			UserID:        params.UserID,
			MeasuredAtUTC: measurement.instant,
			WeightG:       int(rec.Weight.Weight), // Already in grams.
			SourceType:    "garmin",
		}
		if rec.Weight.BMI > 0 {
			v := rec.Weight.BMI
			entry.BMI = &v
		}
		if rec.Weight.BodyFat > 0 {
			v := rec.Weight.BodyFat
			entry.BodyFatPct = &v
		}

		if err := params.DB.UpsertHealthWeightEntry(ctx, entry); err != nil {
			pos.fail(result, "weight", measurement.instant.In(loc).Format(time.DateOnly), err)
			continue
		}
		total++
	}
	slog.Info("garmin health: imported weight entries", "count", total)
	return total
}

func (s *StepsImporter) importBloodPressure(ctx context.Context, params ImportParams, state string, loc *time.Location, result *ImportResult) int {
	records := readJSONFiles[garminBloodPressure](ctx, params.Source, pressureGlob, "blood_pressure", result)
	total := 0
	for pos, rec := range records {
		if rec.BloodPressure == nil || rec.MetaData == nil {
			continue
		}
		measurement, err := pressureMeasurement(rec.MetaData.MeasurementTimestampGMT, rec.MetaData.CalendarDate, loc)
		if err != nil {
			pos.report(result, "blood_pressure", "measured_at", exportTimeText(rec.MetaData.MeasurementTimestampGMT), "invalid timestamp format")
			continue
		}
		measuredAt := measurement.instant
		sys := rec.BloodPressure.Systolic
		dia := rec.BloodPressure.Diastolic
		bp := &model.HealthBloodPressure{
			Origin:        model.HealthOrigin{ExportState: state, MeasurementKey: measurement.key, LegacyAt: measurement.legacy},
			UserID:        params.UserID,
			MeasuredAtUTC: measuredAt,
			Systolic:      &sys,
			Diastolic:     &dia,
			SourceType:    "garmin",
		}

		if err := params.DB.UpsertHealthBloodPressure(ctx, bp); err != nil {
			pos.fail(result, "blood_pressure", measuredAt.In(loc).Format(time.DateOnly), err)
			continue
		}
		total++
	}
	slog.Info("garmin health: imported blood pressure records", "count", total)
	return total
}

func (s *StepsImporter) importTrainingReadiness(ctx context.Context, params ImportParams, state string, loc *time.Location, result *ImportResult) int {
	records := readJSONFiles[garminTrainingReadiness](ctx, params.Source, readinessGlob, "readiness", result)

	// Submit every non-empty observation to the same per-field merge used
	// across files and separate imports. Count unique days for progress.
	days := make(map[string]bool)
	for pos, rec := range records {
		calDate := exportCalendarDay(rec.CalendarDate)
		if calDate == "" || (rec.Score == nil && rec.Level == nil && rec.SleepScore == nil &&
			rec.RecoveryTime == nil && rec.AcwrFactorPercent == nil && rec.HRVFactorPercent == nil &&
			rec.SleepHistoryFactorPercent == nil && rec.StressHistoryFactorPercent == nil &&
			rec.RecoveryTimeFactorPercent == nil && rec.HRVWeeklyAverage == nil) {
			continue
		}
		r := &model.HealthReadinessScore{
			UserID:                 params.UserID,
			CalendarDate:           calDate,
			Origin:                 pos.ordered(state, observationTime(rec.Timestamp, rec.TimestampLocal, loc)),
			Score:                  rec.Score,
			Level:                  rec.Level,
			SleepScore:             rec.SleepScore,
			RecoveryTimeMin:        rec.RecoveryTime,
			AcwrPct:                rec.AcwrFactorPercent,
			HRVFactorPct:           rec.HRVFactorPercent,
			SleepHistoryFactorPct:  rec.SleepHistoryFactorPercent,
			StressHistoryFactorPct: rec.StressHistoryFactorPercent,
			RecoveryTimeFactorPct:  rec.RecoveryTimeFactorPercent,
			HRVWeeklyAvgMS:         rec.HRVWeeklyAverage,
			SourceType:             "garmin",
		}

		if err := params.DB.UpsertHealthReadinessScore(ctx, r); err != nil {
			pos.fail(result, "readiness", calDate, err)
			continue
		}
		days[calDate] = true
	}
	slog.Info("garmin health: imported training readiness scores", "count", len(days))
	return len(days)
}

func (s *StepsImporter) importTrainingLoad(ctx context.Context, params ImportParams, state string, result *ImportResult) int {
	records := readJSONFiles[garminTrainingLoad](ctx, params.Source, loadGlob, "training_load", result)

	days := make(map[string]bool)
	for pos, rec := range records {
		calDate := exportCalendarDay(rec.CalendarDate)
		if calDate == "" || (rec.DailyTrainingLoadAcute == nil && rec.DailyTrainingLoadChronic == nil &&
			rec.AcwrPercent == nil && rec.AcwrStatus == nil) {
			continue
		}
		load := &model.HealthTrainingLoad{
			UserID:       params.UserID,
			CalendarDate: calDate,
			Origin:       pos.ordered(state, observationTime(rec.Timestamp, nil, nil)),
			ATLAcute:     rec.DailyTrainingLoadAcute,
			CTLChronic:   rec.DailyTrainingLoadChronic,
			AcwrPct:      rec.AcwrPercent,
			AcwrStatus:   rec.AcwrStatus,
			SourceType:   "garmin",
		}

		if err := params.DB.UpsertHealthTrainingLoad(ctx, load); err != nil {
			pos.fail(result, "training_load", calDate, err)
			continue
		}
		days[calDate] = true
	}
	slog.Info("garmin health: imported training load records", "count", len(days))
	return len(days)
}

func (s *StepsImporter) importFitnessAge(ctx context.Context, params ImportParams, state string, result *ImportResult) int {
	records := readJSONFiles[garminFitnessAge](ctx, params.Source, ageGlob, "fitness_age", result)
	total := 0
	for pos, rec := range records {
		if rec.AsOfDateGmt == "" || rec.CurrentBioAge <= 0 {
			continue
		}
		// Parse "2026-03-01T00:00:00.0" → date only
		calDate := rec.AsOfDateGmt
		if len(calDate) > 10 {
			calDate = calDate[:10]
		}
		age := rec.CurrentBioAge
		fa := &model.HealthFitnessAge{
			Origin:       model.HealthOrigin{ExportState: state},
			UserID:       params.UserID,
			CalendarDate: calDate,
			FitnessAge:   &age,
			SourceType:   "garmin",
		}
		if err := params.DB.UpsertHealthFitnessAge(ctx, fa); err != nil {
			pos.fail(result, "fitness_age", calDate, err)
			continue
		}
		total++
	}
	slog.Info("garmin health: imported fitness age records", "count", total)
	return total
}
